package selfupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/nov12/backupload/internal/container"
)

func TestCompare(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.1.0", "0.1.0", 0},
		{"0.1.0", "v0.1.0", 0},
		{"0.1.0", "0.2.0", -1},
		{"0.10.0", "0.9.9", 1},
		{"1.0.0", "0.99.99", 1},
		{"0.2.0-rc.1", "0.2.0", -1},
		{"0.2.0-rc.2", "0.2.0-rc.10", -1},
		{"0.2.0-alpha", "0.2.0-beta", -1},
		{"0.2.0-1", "0.2.0-alpha", -1},
		{"0.2.0-rc.1", "0.2.0-rc.1.1", -1},
		{"0.0.0-SNAPSHOT-abc1234", "0.1.0", -1},
		{"0.1.0+build.5", "0.1.0", 0},
		{"dev", "0.1.0", -1},
		{"0.1.0", "dev", 1},
		{"dev", "custom", 0},
	}
	for _, tc := range cases {
		if got := Compare(tc.a, tc.b); got != tc.want {
			t.Errorf("Compare(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

// The names must match .goreleaser.yaml's archive name_template.
func TestAssetName(t *testing.T) {
	cases := map[Platform]string{
		{OS: "linux", Arch: "amd64"}:           "backupload-webui_0.2.0_linux_amd64.tar.gz",
		{OS: "linux", Arch: "arm64"}:           "backupload-webui_0.2.0_linux_arm64.tar.gz",
		{OS: "linux", Arch: "arm", ARM: "7"}:   "backupload-webui_0.2.0_linux_armv7.tar.gz",
		{OS: "linux", Arch: "arm", ARM: "6"}:   "backupload-webui_0.2.0_linux_armv6.tar.gz",
		{OS: "linux", Arch: "mips"}:            "backupload-webui_0.2.0_linux_mips_softfloat.tar.gz",
		{OS: "linux", Arch: "mipsle"}:          "backupload-webui_0.2.0_linux_mipsle_softfloat.tar.gz",
		{OS: "linux", Arch: "mips64"}:          "backupload-webui_0.2.0_linux_mips64_softfloat.tar.gz",
		{OS: "linux", Arch: "mips64le"}:        "backupload-webui_0.2.0_linux_mips64le_softfloat.tar.gz",
		{OS: "linux", Arch: "arm", ARM: "5"}:   "backupload-webui_0.2.0_linux_armv5.tar.gz",
		{OS: "linux", Arch: "386"}:             "backupload-webui_0.2.0_linux_386.tar.gz",
		{OS: "linux", Arch: "loong64"}:         "backupload-webui_0.2.0_linux_loong64.tar.gz",
		{OS: "linux", Arch: "riscv64"}:         "backupload-webui_0.2.0_linux_riscv64.tar.gz",
		{OS: "darwin", Arch: "arm64", ARM: ""}: "backupload-webui_0.2.0_darwin_arm64.tar.gz",
	}
	for platform, want := range cases {
		if got := AssetName("backupload-webui", "0.2.0", platform); got != want {
			t.Errorf("AssetName(%v) = %q, want %q", platform, got, want)
		}
	}
}

func TestFindChecksum(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	listing := "garbage line\n" + strings.Repeat("cd", 32) + "  other.tar.gz\n" + strings.ToUpper(sum) + " *pkg.tar.gz\n"
	if got, ok := findChecksum(listing, "pkg.tar.gz"); !ok || got != sum {
		t.Fatalf("findChecksum = %q %v", got, ok)
	}
	if _, ok := findChecksum(listing, "missing.tar.gz"); ok {
		t.Fatal("found a checksum for a missing file")
	}
}

func TestFetchLatest(t *testing.T) {
	status := http.StatusOK
	body := `{"tag_name":"v0.2.0","html_url":"https://example/r","assets":[{"name":"a","browser_download_url":"https://example/a"}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/nov12/backupload/releases/latest" || r.Header.Get("User-Agent") == "" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	setAPIBase(t, server.URL)

	release, err := FetchLatest(context.Background(), server.Client(), DefaultRepo)
	if err != nil || release.Version() != "0.2.0" || release.HTMLURL != "https://example/r" || !release.HasAsset("a") {
		t.Fatalf("FetchLatest = %+v, %v", release, err)
	}

	status = http.StatusNotFound
	if _, err := FetchLatest(context.Background(), server.Client(), DefaultRepo); !errors.Is(err, ErrNoRelease) {
		t.Fatalf("404 must mean no release yet, got %v", err)
	}
	status = http.StatusForbidden
	if _, err := FetchLatest(context.Background(), server.Client(), DefaultRepo); err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Fatalf("403 must explain the rate limit, got %v", err)
	}
	status, body = http.StatusOK, `{"tag_name":"nightly"}`
	if _, err := FetchLatest(context.Background(), server.Client(), DefaultRepo); err == nil {
		t.Fatal("a non-version tag must be rejected")
	}
	if _, err := FetchLatest(context.Background(), server.Client(), "../evil"); err == nil {
		t.Fatal("an invalid repository must be rejected")
	}
}

func setAPIBase(t *testing.T, base string) {
	t.Helper()
	old := APIBase
	APIBase = base
	t.Cleanup(func() { APIBase = old })
}

// ---------- Install ----------

var (
	fakeBinaryOnce sync.Map // key: version output -> *fakeBinary
)

type fakeBinary struct {
	once sync.Once
	data []byte
	err  error
}

// buildFakeBinary compiles a tiny program whose `version` prints output.
func buildFakeBinary(t *testing.T, output string) []byte {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}
	entry, _ := fakeBinaryOnce.LoadOrStore(output, &fakeBinary{})
	fake := entry.(*fakeBinary)
	fake.once.Do(func() {
		dir, err := os.MkdirTemp("", "selfupdate-fake-")
		if err != nil {
			fake.err = err
			return
		}
		defer os.RemoveAll(dir)
		source := fmt.Sprintf("package main\n\nimport (\"fmt\"; \"os\")\n\nfunc main() {\n\tif len(os.Args) > 1 && os.Args[1] == \"version\" {\n\t\tfmt.Println(%q)\n\t}\n}\n", output)
		if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(source), 0o600); err != nil {
			fake.err = err
			return
		}
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module fake\n\ngo 1.21\n"), 0o600); err != nil {
			fake.err = err
			return
		}
		cmd := exec.Command("go", "build", "-o", "fake", ".")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=")
		if out, err := cmd.CombinedOutput(); err != nil {
			fake.err = fmt.Errorf("build fake binary: %v\n%s", err, out)
			return
		}
		fake.data, fake.err = os.ReadFile(filepath.Join(dir, "fake"))
	})
	if fake.err != nil {
		t.Fatal(fake.err)
	}
	return fake.data
}

func tarGz(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, data := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type releaseFixture struct {
	t        *testing.T
	server   *httptest.Server
	files    map[string][]byte
	release  *Release
	platform Platform
	name     string
}

// newReleaseFixture serves a v0.2.0 release whose package for this platform
// contains binary (and checksums.txt listing sum, or the real digest if empty).
func newReleaseFixture(t *testing.T, binary []byte, sum string) *releaseFixture {
	t.Helper()
	f := &releaseFixture{t: t, files: map[string][]byte{}, platform: CurrentPlatform()}
	f.name = AssetName("backupload-webui", "0.2.0", f.platform)
	f.files[f.name] = tarGz(t, map[string][]byte{"README.md": []byte("readme"), "backupload": binary})
	if sum == "" {
		sum = sha(f.files[f.name])
	}
	f.files["checksums.txt"] = []byte(sum + "  " + f.name + "\n")
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := f.files[strings.TrimPrefix(r.URL.Path, "/download/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(data))) // as GitHub does
		_, _ = w.Write(data)
	}))
	t.Cleanup(f.server.Close)
	f.release = &Release{TagName: "v0.2.0"}
	for name := range f.files {
		f.release.Assets = append(f.release.Assets, Asset{Name: name, URL: f.server.URL + "/download/" + name})
	}
	return f
}

// installedExecutable writes an "old" binary into a fresh directory.
func installedExecutable(t *testing.T) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "backupload")
	if err := os.WriteFile(exe, []byte("old binary"), 0o751); err != nil {
		t.Fatal(err)
	}
	return exe
}

func (f *releaseFixture) installer(exe string) *Installer {
	return &Installer{
		Client: f.server.Client(), Executable: exe, AssetPrefix: "backupload-webui",
		VersionSuffix: " (webui)", Platform: f.platform, DownloadDir: f.t.TempDir(),
	}
}

func requireUnix(t *testing.T) {
	if !restartSupported {
		t.Skip("in-place upgrades are not supported on " + runtime.GOOS)
	}
}

func assertUntouched(t *testing.T, exe string) {
	t.Helper()
	data, err := os.ReadFile(exe)
	if err != nil || string(data) != "old binary" {
		t.Fatalf("the installed binary must stay untouched, got %q %v", data, err)
	}
	entries, _ := os.ReadDir(filepath.Dir(exe))
	if len(entries) != 1 {
		t.Fatalf("staging files left next to the executable: %v", entries)
	}
}

func TestInstallReplacesBinary(t *testing.T) {
	requireUnix(t)
	binary := buildFakeBinary(t, "backupload 0.2.0 (webui)")
	f := newReleaseFixture(t, binary, "")
	exe := installedExecutable(t)
	var last [2]int64
	err := f.installer(exe).Install(context.Background(), f.release, func(done, total int64) { last = [2]int64{done, total} })
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	data, _ := os.ReadFile(exe)
	if !bytes.Equal(data, binary) {
		t.Fatal("the executable was not replaced with the packaged binary")
	}
	info, _ := os.Stat(exe)
	if info.Mode().Perm() != 0o751 {
		t.Fatalf("permissions not kept: %v", info.Mode().Perm())
	}
	if size := int64(len(f.files[f.name])); last != [2]int64{size, size} {
		t.Fatalf("progress = %v, want [%d %d]", last, size, size)
	}
	if entries, _ := os.ReadDir(filepath.Dir(exe)); len(entries) != 1 {
		t.Fatalf("staging files left behind: %v", entries)
	}
	if out, err := exec.Command(exe, "version").Output(); err != nil || strings.TrimSpace(string(out)) != "backupload 0.2.0 (webui)" {
		t.Fatalf("installed binary: %q %v", out, err)
	}
}

func TestInstallRejectsChecksumMismatch(t *testing.T) {
	requireUnix(t)
	f := newReleaseFixture(t, buildFakeBinary(t, "backupload 0.2.0 (webui)"), strings.Repeat("0", 64))
	exe := installedExecutable(t)
	if err := f.installer(exe).Install(context.Background(), f.release, nil); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("expected a checksum mismatch, got %v", err)
	}
	assertUntouched(t, exe)
}

func TestInstallRejectsWrongVersionOrFlavour(t *testing.T) {
	requireUnix(t)
	for _, output := range []string{"backupload 0.2.0", "backupload 0.1.9 (webui)"} {
		f := newReleaseFixture(t, buildFakeBinary(t, output), "")
		exe := installedExecutable(t)
		err := f.installer(exe).Install(context.Background(), f.release, nil)
		if err == nil || !strings.Contains(err.Error(), "expected \"backupload 0.2.0 (webui)\"") {
			t.Fatalf("%q: expected a version mismatch, got %v", output, err)
		}
		assertUntouched(t, exe)
	}
}

func TestInstallRejectsNonExecutable(t *testing.T) {
	requireUnix(t)
	f := newReleaseFixture(t, []byte("#!/bin/sh\necho 'backupload 0.2.0 (webui)'\n"), "")
	exe := installedExecutable(t)
	if err := f.installer(exe).Install(context.Background(), f.release, nil); err == nil || !strings.Contains(err.Error(), "not an executable") {
		t.Fatalf("expected the script to be rejected, got %v", err)
	}
	assertUntouched(t, exe)
}

func TestInstallMissingAssetOrChecksum(t *testing.T) {
	requireUnix(t)
	f := newReleaseFixture(t, buildFakeBinary(t, "backupload 0.2.0 (webui)"), "")
	exe := installedExecutable(t)
	in := f.installer(exe)
	in.Platform = Platform{OS: "linux", Arch: "riscv64"}
	if err := in.Install(context.Background(), f.release, nil); !errors.Is(err, ErrNoAsset) {
		t.Fatalf("expected ErrNoAsset, got %v", err)
	}
	f.files["checksums.txt"] = []byte(strings.Repeat("ab", 32) + "  something-else.tar.gz\n")
	if err := f.installer(exe).Install(context.Background(), f.release, nil); !errors.Is(err, ErrChecksumMissing) {
		t.Fatalf("expected ErrChecksumMissing, got %v", err)
	}
	assertUntouched(t, exe)
}

func TestInstallIsExclusive(t *testing.T) {
	requireUnix(t)
	f := newReleaseFixture(t, buildFakeBinary(t, "backupload 0.2.0 (webui)"), "")
	exe := installedExecutable(t)
	lock, err := tryInstallLock(exe)
	if err != nil || lock == nil {
		t.Fatalf("take lock: %v %v", lock, err)
	}
	defer lock.Close()
	if err := f.installer(exe).Install(context.Background(), f.release, nil); !errors.Is(err, ErrBusy) {
		t.Fatalf("expected ErrBusy while another upgrade holds the lock, got %v", err)
	}
	assertUntouched(t, exe)
}

func TestCheckInstallable(t *testing.T) {
	requireUnix(t)
	exe := installedExecutable(t)
	if err := CheckInstallable(exe); err != nil {
		t.Fatalf("writable directory rejected: %v", err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root can write to read-only directories")
	}
	dir := filepath.Dir(exe)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o755)
	if err := CheckInstallable(exe); !errors.Is(err, ErrNotWritable) {
		t.Fatalf("expected ErrNotWritable, got %v", err)
	}
}

func TestCheckInstallableInContainer(t *testing.T) {
	t.Setenv(container.EnvVar, "1")
	if err := CheckInstallable(filepath.Join(t.TempDir(), "backupload")); !errors.Is(err, ErrContainer) {
		t.Fatalf("expected ErrContainer, got %v", err)
	}
}

func TestReleaseJSONFields(t *testing.T) {
	var release Release
	if err := json.Unmarshal([]byte(`{"tag_name":"v1.2.3","html_url":"u","assets":[{"name":"n","browser_download_url":"d"}]}`), &release); err != nil {
		t.Fatal(err)
	}
	if release.Version() != "1.2.3" || release.Assets[0].URL != "d" {
		t.Fatalf("unexpected decode: %+v", release)
	}
}
