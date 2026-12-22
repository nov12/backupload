package runner

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nov12/backupload/internal/config"
)

func checkConfig(storages map[string]config.Storage, targets ...string) config.Config {
	task := config.Task{Name: "docs", Sources: []string{"/src"}}
	for _, name := range targets {
		task.Targets = append(task.Targets, config.TaskTarget{Storage: name, RemotePath: "/backup/{task}/"})
	}
	disabled := false
	return config.Config{
		Storage: storages,
		Tasks: []config.Task{task, {Name: "off", Enabled: &disabled, Sources: []string{"/src"},
			Targets: []config.TaskTarget{{Storage: targets[0]}}}},
	}
}

func TestCheckTargetsWebDAV(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var methods []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		methods = append(methods, r.Method+" "+r.URL.Path)
		mu.Unlock()
		user, pass, _ := r.BasicAuth()
		switch {
		case user == "u" && pass == "upload-only":
			w.WriteHeader(http.StatusForbidden)
		case user != "u" || pass != "good":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	storages := map[string]config.Storage{
		"good":        {Type: "webdav", Endpoint: server.URL, Username: "u", Password: "good"},
		"bad":         {Type: "webdav", Endpoint: server.URL, Username: "u", Password: "bad"},
		"upload-only": {Type: "webdav", Endpoint: server.URL, Username: "u", Password: "upload-only"},
	}
	results, err := CheckTargets(context.Background(), checkConfig(storages, "good", "bad", "upload-only"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if results[2].Err != nil || !strings.Contains(results[2].Note, "403") {
		t.Fatalf("an upload-only share (403 on lookups) is no failure: %+v", results[2])
	}
	results = results[:2]
	if len(results) != 2 {
		t.Fatalf("the disabled task must be skipped: %+v", results)
	}
	if results[0].Err != nil || results[0].Task != "docs" || results[0].RemotePath != "/backup/docs/" {
		t.Fatalf("good credentials: %+v", results[0])
	}
	if results[1].Err == nil || !strings.Contains(results[1].Err.Error(), "401") {
		t.Fatalf("bad credentials must fail: %+v", results[1])
	}
	mu.Lock()
	defer mu.Unlock()
	for _, m := range methods {
		if !strings.HasPrefix(m, "HEAD ") {
			t.Fatalf("the check must only read, got %s", m)
		}
	}

	only := map[string]struct{}{"off": {}}
	if results, _ := CheckTargets(context.Background(), checkConfig(storages, "good", "bad"), only); len(results) != 0 {
		t.Fatalf("disabled tasks are never checked: %+v", results)
	}
}

// A HEAD answer has no body: after a refused lookup, S3 keys are told apart
// by the error code of a listing.
func TestS3AccessResult(t *testing.T) {
	t.Parallel()
	if note, err := s3AccessResult("AccessDenied", errors.New("denied")); err != nil || !strings.Contains(note, "write-only") {
		t.Fatalf("a write-only key: %q %v", note, err)
	}
	for _, code := range []string{"InvalidAccessKeyId", "SignatureDoesNotMatch", "NoSuchBucket", ""} {
		if _, err := s3AccessResult(code, errors.New(code)); err == nil {
			t.Errorf("%s must fail the check", code)
		}
	}
}

func TestCheckTargetsFilesystem(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	missingLocal := filepath.Join(dir, "later")
	existing := filepath.Join(dir, "root")
	if err := os.MkdirAll(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	portNumber, _ := strconv.Atoi(port)

	storages := map[string]config.Storage{
		"later":     {Type: "local", Root: missingLocal},
		"local":     {Type: "local", Root: existing},
		"unmounted": {Type: "nfs", Root: filepath.Join(dir, "mnt"), Host: host, Port: portNumber},
	}
	cfg := checkConfig(storages, "later", "local", "unmounted")
	cfg.Tasks[1].Targets = nil
	cfg.Tasks[1].KeepArchiveMode = nil
	results, err := CheckTargets(context.Background(), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Err != nil || !strings.Contains(results[0].Note, "first run creates it") {
		t.Fatalf("missing local root: %+v", results[0])
	}
	if _, err := os.Stat(missingLocal); !os.IsNotExist(err) {
		t.Fatal("the check must not create the local root")
	}
	if results[1].Err != nil || results[1].Note != "" {
		t.Fatalf("existing local root: %+v", results[1])
	}
	if entries, _ := os.ReadDir(existing); len(entries) != 0 {
		t.Fatalf("the check must leave nothing behind: %v", entries)
	}
	if results[2].Err == nil || !strings.Contains(results[2].Err.Error(), "mounted") {
		t.Fatalf("an unmounted share must fail: %+v", results[2])
	}
}
