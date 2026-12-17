package runner

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nov12/backupload/internal/config"
)

// fakeUploader lets tests script the behaviour of Upload.
type fakeUploader struct {
	upload func(ctx context.Context, localFile string, progress ProgressFunc) error
	closed *atomic.Int32
}

func (f *fakeUploader) EnsureDir(context.Context, string) error { return nil }
func (f *fakeUploader) Stat(context.Context, string) (RemoteInfo, error) {
	return RemoteInfo{Size: -1}, nil
}
func (f *fakeUploader) Upload(ctx context.Context, localFile, _ string, progress ProgressFunc) error {
	return f.upload(ctx, localFile, progress)
}
func (f *fakeUploader) Close() error {
	if f.closed != nil {
		f.closed.Add(1)
	}
	return nil
}

func writeTempFile(t *testing.T, size int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "artifact.bin")
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	return path
}

func quietLogger() *leveledLogger { return newLeveledLogger(io.Discard, "error") }

func TestTransferOptions_TLSVerifiedByDefault(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name    string
		setting *bool
		want    bool
	}{
		{"unset verifies", nil, false},
		{"explicit false verifies", &no, false},
		{"explicit true skips", &yes, true},
	}
	for _, tc := range cases {
		storage := config.Storage{Type: "ftp", TLSSkipVerify: tc.setting}
		got := TransferOptionsForTarget(config.GlobalConfig{}, storage, config.ResolvedTarget{}).TLSSkipVerify
		if got != tc.want {
			t.Errorf("%s: TLSSkipVerify = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestUploadWithRetry_StallTimeoutAbortsStuckTransfer(t *testing.T) {
	t.Parallel()

	local := writeTempFile(t, 1024)
	factory := func(context.Context) (Uploader, error) {
		return &fakeUploader{upload: func(ctx context.Context, _ string, progress ProgressFunc) error {
			progress(100) // some progress, then the connection hangs
			<-ctx.Done()
			return ctx.Err()
		}}, nil
	}

	start := time.Now()
	err := uploadWithRetry(context.Background(), quietLogger(), factory, local, "/r/f", 1, false,
		TransferOptions{StallTimeout: 200 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "upload stalled") {
		t.Fatalf("expected stall error, got %v", err)
	}
	var stalled errUploadStalled
	if !errors.As(err, &stalled) {
		t.Fatalf("expected errUploadStalled in chain, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("stall detection too slow: %s", elapsed)
	}
}

func TestUploadWithRetry_SlowButSteadyTransferIsNotAborted(t *testing.T) {
	t.Parallel()

	const size = 1000
	local := writeTempFile(t, size)
	factory := func(context.Context) (Uploader, error) {
		return &fakeUploader{upload: func(ctx context.Context, _ string, progress ProgressFunc) error {
			// Runs ~6x longer than stall_timeout, but keeps making progress.
			for sent := 0; sent < size; sent += 100 {
				select {
				case <-ctx.Done():
					return context.Cause(ctx)
				case <-time.After(60 * time.Millisecond):
				}
				progress(100)
			}
			// Body fully sent: server takes a while to answer; must not count as a stall.
			select {
			case <-ctx.Done():
				return context.Cause(ctx)
			case <-time.After(400 * time.Millisecond):
			}
			return nil
		}}, nil
	}

	err := uploadWithRetry(context.Background(), quietLogger(), factory, local, "/r/f", 1, false,
		TransferOptions{StallTimeout: 150 * time.Millisecond})
	if err != nil {
		t.Fatalf("steady upload must succeed, got %v", err)
	}
}

func TestUploadWithRetry_UploadTimeout(t *testing.T) {
	t.Parallel()

	local := writeTempFile(t, 10)
	factory := func(context.Context) (Uploader, error) {
		return &fakeUploader{upload: func(ctx context.Context, _ string, progress ProgressFunc) error {
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(10 * time.Millisecond):
					progress(0) // alive, but never finishes
				}
			}
		}}, nil
	}

	err := uploadWithRetry(context.Background(), quietLogger(), factory, local, "/r/f", 1, false,
		TransferOptions{UploadTimeout: 150 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "upload_timeout 150ms exceeded") {
		t.Fatalf("expected upload_timeout error, got %v", err)
	}
}

func TestUploadWithRetry_OpensFreshConnectionPerAttempt(t *testing.T) {
	t.Parallel()

	local := writeTempFile(t, 10)
	var opened, closed atomic.Int32
	factory := func(context.Context) (Uploader, error) {
		attempt := opened.Add(1)
		if attempt == 1 {
			return nil, errors.New("dial: connection refused") // connect failures are retried too
		}
		return &fakeUploader{closed: &closed, upload: func(context.Context, string, ProgressFunc) error {
			if attempt == 2 {
				return errors.New("connection reset by peer")
			}
			return nil
		}}, nil
	}

	if err := uploadWithRetry(context.Background(), quietLogger(), factory, local, "/r/f", 3, false, TransferOptions{}); err != nil {
		t.Fatalf("expected third attempt to succeed, got %v", err)
	}
	if opened.Load() != 3 || closed.Load() != 2 {
		t.Fatalf("expected 3 connections opened and 2 closed, got opened=%d closed=%d", opened.Load(), closed.Load())
	}
}

// A WebDAV transfer that takes far longer than connect_timeout must succeed:
// this is exactly the old bug (http.Client.Timeout capped the whole PUT at 60s).
func TestWebDAVUploader_LongTransferNotCappedByConnectTimeout(t *testing.T) {
	t.Parallel()

	const size = 256 * 1024
	var gotLength int64
	var gotChunked bool
	var received atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			w.WriteHeader(http.StatusCreated)
			return
		}
		gotLength = r.ContentLength
		gotChunked = len(r.TransferEncoding) > 0
		buf := make([]byte, 16*1024)
		for {
			n, err := r.Body.Read(buf)
			received.Add(int64(n))
			if err != nil {
				break
			}
			time.Sleep(60 * time.Millisecond) // slow link: ~1s total
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()

	opts := TransferOptions{ConnectTimeout: 200 * time.Millisecond, StallTimeout: 2 * time.Second}
	factory := func(context.Context) (Uploader, error) {
		return newWebDAVUploader(config.Storage{Type: "webdav", Endpoint: server.URL, Username: "u", Password: "p"}, opts)
	}

	local := writeTempFile(t, size)
	start := time.Now()
	if err := uploadWithRetry(context.Background(), quietLogger(), factory, local, "/f.bin", 1, false, opts); err != nil {
		t.Fatalf("slow upload must not be cut off: %v", err)
	}
	if time.Since(start) < 4*opts.ConnectTimeout {
		t.Fatalf("test did not exercise a long transfer (took %s)", time.Since(start))
	}
	if received.Load() != size {
		t.Fatalf("server received %d bytes, want %d", received.Load(), size)
	}
	if gotLength != size || gotChunked {
		t.Fatalf("expected Content-Length %d without chunked encoding, got length=%d chunked=%t", size, gotLength, gotChunked)
	}
}

// A server that stops reading mid-upload blocks the client's socket writes;
// the stall watchdog must still abort the real HTTP transfer.
func TestWebDAVUploader_StalledServerIsAborted(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			w.WriteHeader(http.StatusCreated)
			return
		}
		_, _ = io.CopyN(io.Discard, r.Body, 64*1024)
		<-release // stop reading: TCP buffers fill up and the client blocks
	}))
	defer server.Close()
	defer close(release)

	opts := TransferOptions{ConnectTimeout: time.Second, StallTimeout: 300 * time.Millisecond}
	factory := func(context.Context) (Uploader, error) {
		return newWebDAVUploader(config.Storage{Type: "webdav", Endpoint: server.URL, Username: "u", Password: "p"}, opts)
	}

	local := writeTempFile(t, 48*1024*1024) // larger than loopback socket buffers
	start := time.Now()
	err := uploadWithRetry(context.Background(), quietLogger(), factory, local, "/f.bin", 1, false, opts)
	if err == nil || !strings.Contains(err.Error(), "upload stalled") {
		t.Fatalf("expected stall error, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("stalled upload was not aborted promptly: %s", elapsed)
	}
	t.Logf("aborted after %s: %v", time.Since(start).Round(time.Millisecond), err)
}

// The FTP library ignores contexts; a hung server must still be escaped.
func TestFTPUploader_HungServerIsInterruptedByContext(t *testing.T) {
	t.Parallel()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		_, _ = conn.Write([]byte("220 ready\r\n"))
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			switch {
			case strings.HasPrefix(line, "USER"):
				_, _ = conn.Write([]byte("331 password please\r\n"))
			case strings.HasPrefix(line, "PASS"):
				_, _ = conn.Write([]byte("230 logged in\r\n"))
			case strings.HasPrefix(line, "FEAT"):
				_, _ = conn.Write([]byte("211 no features\r\n"))
			case strings.HasPrefix(line, "TYPE"), strings.HasPrefix(line, "OPTS"):
				_, _ = conn.Write([]byte("200 ok\r\n"))
			default:
				// MKD and friends: never answer.
			}
		}
	}()

	port := listener.Addr().(*net.TCPAddr).Port
	uploader, err := newFTPUploader(context.Background(), config.Storage{Type: "ftp", Host: "127.0.0.1", Port: port, Username: "u", Password: "p"}, testTransfer)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer uploader.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = uploader.EnsureDir(ctx, "/a/b")
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline error, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("hung FTP command was not interrupted promptly: %s", elapsed)
	}
}

func pendingOnlyConfig(server *mockWebDAVServer, workDir, outputDir string, sources []string) config.Config {
	return config.Config{
		Global: config.GlobalConfig{
			WorkDir:   workDir,
			StateFile: filepath.Join(workDir, "state.json"),
			BackupOptions: config.BackupOptions{
				Compress:         boolPtr(true),
				ArchiveFormat:    stringPtr("tar.gz"),
				CompressionLevel: stringPtr("default"),
				OutputDir:        stringPtr(outputDir),
				FileNameTemplate: stringPtr("{task}_{rand}.{ext}"),
				DateFormat:       stringPtr("{y}{m}{d}"),
				TimeFormat:       stringPtr("{h}{m}{s}"),
				KeepArchiveMode:  stringPtr("all"),
			},
		},
		Storage: map[string]config.Storage{
			"web": {Type: "webdav", Endpoint: server.URL(), Username: "user", Password: "pass", Retry: 1},
		},
		Tasks: []config.Task{{
			Name:    "docs",
			Enabled: boolPtr(true),
			Sources: sources,
			Targets: []config.TaskTarget{{Storage: "web", RemotePath: "/backup/docs/"}},
		}},
	}
}

func TestRunner_PendingOnlyUploadsPendingWithoutBuilding(t *testing.T) {
	t.Parallel()

	server := newMockWebDAVServer("user", "pass")
	defer server.Close()

	work := t.TempDir()
	workDir := filepath.Join(work, "workdir")
	outputDir := filepath.Join(work, "out")
	pendingDir := config.PendingDirFor(workDir, "docs")
	if err := os.MkdirAll(pendingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pending := filepath.Join(pendingDir, "docs_20260101.tar.gz")
	if err := os.WriteFile(pending, []byte("old archive"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Source does not exist: pending-only must not even try to collect it.
	cfg := pendingOnlyConfig(server, workDir, outputDir, []string{filepath.Join(work, "missing")})
	engine := NewEngine(&bytes.Buffer{}, "debug")

	// Dry-run lists but does not upload.
	if err := engine.Run(context.Background(), cfg, RunOptions{PendingOnly: true, DryRun: true}); err != nil {
		t.Fatalf("pending-only dry-run: %v", err)
	}
	if server.putCalls != 0 {
		t.Fatalf("dry-run must not upload, putCalls=%d", server.putCalls)
	}
	if _, err := os.Stat(pending); err != nil {
		t.Fatalf("dry-run must keep the pending archive: %v", err)
	}

	if err := engine.Run(context.Background(), cfg, RunOptions{PendingOnly: true}); err != nil {
		t.Fatalf("pending-only run: %v", err)
	}
	if server.putCalls != 1 {
		t.Fatalf("expected exactly the pending archive to be uploaded, putCalls=%d", server.putCalls)
	}
	if _, ok := server.files["/backup/docs/docs_20260101.tar.gz"]; !ok {
		t.Fatalf("pending archive not found on server, files=%v", server.files)
	}
	if _, err := os.Stat(filepath.Join(outputDir, "docs_20260101.tar.gz")); err != nil {
		t.Fatalf("uploaded archive should be moved to output_dir: %v", err)
	}
	if entries, _ := os.ReadDir(pendingDir); len(entries) != 0 {
		t.Fatalf("pending_dir should be empty, has %d file(s)", len(entries))
	}

	// Nothing pending any more: a second pending-only run is a successful no-op.
	if err := engine.Run(context.Background(), cfg, RunOptions{PendingOnly: true}); err != nil {
		t.Fatalf("pending-only with empty queue: %v", err)
	}
	if server.putCalls != 1 {
		t.Fatalf("expected no further uploads, putCalls=%d", server.putCalls)
	}
}
