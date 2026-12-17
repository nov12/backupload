package config

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func targetsOf(t *testing.T, content string) []ResolvedTarget {
	t.Helper()
	cfg, err := loadString(t, content)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	tasks, err := ResolveTasks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return tasks[0].Targets
}

// local/nfs/smb remote paths mean the same as for webdav/ftp/s3: a path inside
// the storage. With root, remote_path is the default path inside it.
func TestFilesystemStorageWithRoot(t *testing.T) {
	t.Parallel()
	targets := targetsOf(t, `
[storage.nas]
type = "nfs"
host = "nas.lan"
root = "/mnt/nas"
remote_path = "/backup/default/"

[[tasks]]
name = "docs"
sources = ["./docs"]

[[tasks.targets]]
storage = "nas"

[[tasks.targets]]
storage = "nas"
remote_path = "/backup/documents/"
subdir = "{task}/"
`)
	want := []struct{ remote, local string }{
		{"/backup/default/", filepath.Join("/mnt/nas", "backup", "default")},
		{"/backup/documents/docs/", filepath.Join("/mnt/nas", "backup", "documents", "docs")},
	}
	for i, w := range want {
		if targets[i].ResolvedRemotePath != w.remote || targets[i].LocalPath != filepath.Clean(w.local) {
			t.Fatalf("target %d: remote=%q local=%q, want %q -> %q", i, targets[i].ResolvedRemotePath, targets[i].LocalPath, w.remote, w.local)
		}
	}
}

// Without root (0.6.x style), remote_path is the root: an inherited target
// writes directly into it, an overriding remote_path is a path inside it —
// never a path on the local disk outside the storage.
func TestFilesystemStorageWithoutRootKeepsLegacyMeaning(t *testing.T) {
	t.Parallel()
	targets := targetsOf(t, `
[storage.nas]
type = "nfs"
host = "nas.lan"
remote_path = "/mnt/nas"

[[tasks]]
name = "docs"
sources = ["./docs"]

[[tasks.targets]]
storage = "nas"

[[tasks.targets]]
storage = "nas"
remote_path = "/backup/documents/"
`)
	if targets[0].LocalPath != filepath.Clean("/mnt/nas") {
		t.Fatalf("inherited target must write into the root (no nesting), got %q", targets[0].LocalPath)
	}
	if targets[1].LocalPath != filepath.Join("/mnt/nas", "backup", "documents") {
		t.Fatalf("target remote_path must stay inside the share, got %q", targets[1].LocalPath)
	}
}

func TestRemotePathsCannotLeaveTheStorage(t *testing.T) {
	t.Parallel()
	base := `
[storage.box]
type = "local"
root = "./box"
%STORAGE%

[storage.dav]
type = "webdav"
endpoint = "https://dav.example.com/files/"
username = "u"
password = "p"

[[tasks]]
name = "docs"
sources = ["./docs"]

[[tasks.targets]]
storage = "%TARGET_STORAGE%"
%TARGET%
`
	cases := map[string][3]string{
		"target remote_path": {"", "box", `remote_path = "../outside/"`},
		"target subdir":      {"", "box", `subdir = "a/../../b"`},
		"storage path":       {`remote_path = "/x/../../y"`, "box", ""},
		"windows separators": {"", "box", `remote_path = '..\outside'`},
		"webdav too":         {"", "dav", `remote_path = "../../other-user/"`},
	}
	for name, c := range cases {
		content := strings.NewReplacer("%STORAGE%", c[0], "%TARGET_STORAGE%", c[1], "%TARGET%", c[2]).Replace(base)
		_, err := loadString(t, content)
		if err == nil || !strings.Contains(err.Error(), "..") {
			t.Fatalf("%s: expected a \"..\" validation error, got %v", name, err)
		}
	}

	// A root-less storage's remote_path is a local directory and may be relative.
	if _, err := loadString(t, strings.NewReplacer("%STORAGE%", "", "%TARGET_STORAGE%", "box", "%TARGET%", "").Replace(
		strings.Replace(base, `root = "./box"`, `remote_path = "../backups"`, 1))); err != nil {
		t.Fatalf("root-less remote_path may point anywhere locally: %v", err)
	}
}

func TestResolveLocalPath(t *testing.T) {
	t.Parallel()
	root := filepath.Join("srv", "backup")
	ok := map[string]string{
		"":                root,
		"/":               root,
		"/a/b/file":       filepath.Join(root, "a", "b", "file"),
		"a//b/./c":        filepath.Join(root, "a", "b", "c"),
		`win\style\path`:  filepath.Join(root, "win", "style", "path"),
		"/backup/docs/x/": filepath.Join(root, "backup", "docs", "x"),
	}
	for in, want := range ok {
		got, err := ResolveLocalPath(root, in)
		if err != nil || got != want {
			t.Fatalf("ResolveLocalPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := []string{"../x", "/a/../../x", `a\..\..\x`, ".."}
	if runtime.GOOS == "windows" {
		bad = append(bad, "C:/Windows", "/NUL")
	}
	for _, in := range bad {
		if got, err := ResolveLocalPath(root, in); err == nil {
			t.Fatalf("ResolveLocalPath(%q) = %q; expected an error", in, got)
		}
	}
}
