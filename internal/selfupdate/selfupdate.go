// Package selfupdate upgrades the running backupload binary to a release
// published on GitHub.
//
// The web UI's upgrade banner and `backupload upgrade` use it. An upgrade
// downloads the release package for this platform, checks it against the
// release's checksums.txt, runs the new binary once (`version`) and only then
// renames it over the old one. Any failure leaves the installed binary
// untouched.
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
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/nov12/backupload/internal/container"
)

// DefaultRepo is the GitHub repository releases are fetched from.
const DefaultRepo = "nov12/backupload"

// APIBase is the GitHub API endpoint. Tests point it at a local server; an
// end-to-end test build can override it with -ldflags "-X ...APIBase=...".
var APIBase = "https://api.github.com"

const (
	userAgent         = "backupload-selfupdate"
	checksumsName     = "checksums.txt"
	binaryName        = "backupload"
	maxExecutableSize = 256 << 20
	maxArchiveSize    = 512 << 20
	verifyTimeout     = 2 * time.Minute // UPX-packed builds unpack slowly on routers
)

var (
	// ErrNoRelease reports that the repository has no published release yet.
	ErrNoRelease = errors.New("no release has been published yet")
	// ErrNoAsset reports that a release has no package for this platform.
	ErrNoAsset = errors.New("the release has no package for this platform")
	// ErrChecksumMissing reports that checksums.txt does not cover the package.
	ErrChecksumMissing = errors.New("the release has no checksum for the package")
	// ErrChecksumMismatch reports a package that does not match checksums.txt.
	ErrChecksumMismatch = errors.New("package checksum mismatch")
	// ErrUnsupported reports an operating system without in-place upgrades.
	ErrUnsupported = errors.New("in-place upgrades are not supported on this operating system")
	// ErrNotWritable reports that the binary's directory cannot be written.
	ErrNotWritable = errors.New("the directory of the executable is not writable")
	// ErrExecutableGone reports that the running binary was deleted or replaced.
	ErrExecutableGone = errors.New("the running executable no longer exists (deleted or replaced)")
	// ErrContainer reports the container image, where an upgraded binary would
	// be lost with the container.
	ErrContainer = errors.New("this is the container image: upgrade by pulling the new image and recreating the container")
	// ErrBusy reports that another process is upgrading the same binary.
	ErrBusy = errors.New("another upgrade of this binary is in progress")
)

// Asset is one file attached to a release.
type Asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

// Release is the subset of the GitHub release payload used here.
type Release struct {
	TagName string  `json:"tag_name"`
	HTMLURL string  `json:"html_url"`
	Assets  []Asset `json:"assets"`
}

// Version is the release version as compiled into its binaries (tag without "v").
func (r *Release) Version() string {
	return strings.TrimPrefix(r.TagName, "v")
}

func (r *Release) asset(name string) (Asset, bool) {
	for _, asset := range r.Assets {
		if asset.Name == name {
			return asset, true
		}
	}
	return Asset{}, false
}

// HasAsset reports whether the release contains a file with this name.
func (r *Release) HasAsset(name string) bool {
	_, ok := r.asset(name)
	return ok
}

var repoPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// FetchLatest returns the latest published (non-draft, non-prerelease) release.
func FetchLatest(ctx context.Context, client *http.Client, repo string) (*Release, error) {
	if !repoPattern.MatchString(repo) {
		return nil, fmt.Errorf("invalid repository %q, want owner/name", repo)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, APIBase+"/repos/"+repo+"/releases/latest", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, ErrNoRelease
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
		return nil, fmt.Errorf("GitHub API rate limit or access denied (%s); try again later", resp.Status)
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("GitHub API: unexpected status %s", resp.Status)
	}
	var release Release
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&release); err != nil {
		return nil, fmt.Errorf("decode release: %w", err)
	}
	if _, ok := parseVersion(release.TagName); !ok {
		return nil, fmt.Errorf("latest release tag %q is not a version", release.TagName)
	}
	return &release, nil
}

// version is a parsed semantic version.
type version struct {
	core [3]int
	pre  []string
}

var versionPattern = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)

func parseVersion(value string) (version, bool) {
	match := versionPattern.FindStringSubmatch(strings.TrimSpace(value))
	if match == nil {
		return version{}, false
	}
	var v version
	for i := range v.core {
		v.core[i], _ = strconv.Atoi(match[i+1])
	}
	if match[4] != "" {
		v.pre = strings.Split(match[4], ".")
	}
	return v, true
}

// Compare orders two versions by semantic-version precedence and returns -1,
// 0 or 1. A pre-release sorts before its release (0.2.0-rc.1 < 0.2.0).
// Strings that are not versions sort below every version, so a self-built
// "dev" binary treats any release as newer.
func Compare(a, b string) int {
	va, okA := parseVersion(a)
	vb, okB := parseVersion(b)
	switch {
	case !okA && !okB:
		return 0
	case !okA:
		return -1
	case !okB:
		return 1
	}
	for i := range va.core {
		if va.core[i] != vb.core[i] {
			return sign(va.core[i] - vb.core[i])
		}
	}
	return comparePrerelease(va.pre, vb.pre)
}

func comparePrerelease(a, b []string) int {
	switch {
	case len(a) == 0 && len(b) == 0:
		return 0
	case len(a) == 0:
		return 1
	case len(b) == 0:
		return -1
	}
	for i := 0; i < len(a) && i < len(b); i++ {
		na, errA := strconv.Atoi(a[i])
		nb, errB := strconv.Atoi(b[i])
		switch {
		case errA == nil && errB == nil:
			if na != nb {
				return sign(na - nb)
			}
		case errA == nil: // numeric identifiers sort before alphanumeric ones
			return -1
		case errB == nil:
			return 1
		default:
			if c := strings.Compare(a[i], b[i]); c != 0 {
				return c
			}
		}
	}
	return sign(len(a) - len(b))
}

func sign(value int) int {
	switch {
	case value < 0:
		return -1
	case value > 0:
		return 1
	}
	return 0
}

// Platform identifies which release package matches a binary.
type Platform struct {
	OS   string
	Arch string
	// ARM is GOARM for 32-bit ARM builds ("5", "6" or "7"); empty when unknown.
	ARM string
}

// CurrentPlatform describes the running binary, using the GOARM value
// recorded in its build information.
func CurrentPlatform() Platform {
	platform := Platform{OS: runtime.GOOS, Arch: runtime.GOARCH}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "GOARM" {
				// Since Go 1.22 the value may carry a float mode: "7,hardfloat".
				platform.ARM, _, _ = strings.Cut(setting.Value, ",")
			}
		}
	}
	return platform
}

func (p Platform) String() string {
	if p.Arch == "arm" && p.ARM != "" {
		return p.OS + "/armv" + p.ARM
	}
	return p.OS + "/" + p.Arch
}

// AssetName returns the release archive built for p, named as in .goreleaser.yaml:
//
//	<prefix>_<version>_<os>_<arch>[v<goarm>][_softfloat].tar.gz
//
// MIPS and MIPS64 releases are softfloat builds, which run on CPUs with or
// without an FPU, so every MIPS binary upgrades to them.
func AssetName(prefix, version string, p Platform) string {
	arch := p.Arch
	switch p.Arch {
	case "arm":
		if p.ARM != "" {
			arch += "v" + p.ARM
		}
	case "mips", "mipsle", "mips64", "mips64le":
		arch += "_softfloat"
	}
	return fmt.Sprintf("%s_%s_%s_%s.tar.gz", prefix, version, p.OS, arch)
}

// Executable returns the path of the running binary with symlinks resolved:
// the file an upgrade replaces.
func Executable() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate executable: %w", err)
	}
	if strings.HasSuffix(executable, " (deleted)") {
		return "", fmt.Errorf("%w: %s", ErrExecutableGone, strings.TrimSuffix(executable, " (deleted)"))
	}
	resolved, err := filepath.EvalSymlinks(executable)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: %s", ErrExecutableGone, executable)
		}
		return "", fmt.Errorf("resolve executable %s: %w", executable, err)
	}
	return resolved, nil
}

// CheckInstallable reports whether executable can be replaced in place.
func CheckInstallable(executable string) error {
	if container.Image() {
		return ErrContainer
	}
	if !restartSupported {
		return ErrUnsupported
	}
	dir := filepath.Dir(executable)
	probe, err := os.CreateTemp(dir, ".backupload-write-test-")
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrNotWritable, dir, err)
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return nil
}

// Installer replaces Executable with a release package.
type Installer struct {
	Client     *http.Client
	Executable string
	// AssetPrefix selects the package flavour, e.g. "backupload-webui".
	AssetPrefix string
	// VersionSuffix is what the new binary's `version` output ends with after
	// the version number, e.g. " (webui)"; it guards against the wrong flavour.
	VersionSuffix string
	Platform      Platform
	// DownloadDir holds the downloaded package (default os.TempDir()), so the
	// binary's own filesystem, often a router's small flash, only has to fit
	// the extracted binary.
	DownloadDir string
}

// Install upgrades the executable to release. progress, if not nil, receives
// the downloaded and total bytes of the package (total is -1 when unknown).
func (in *Installer) Install(ctx context.Context, release *Release, progress func(done, total int64)) error {
	if !restartSupported {
		return ErrUnsupported
	}
	lock, err := tryInstallLock(in.Executable)
	if err != nil {
		return fmt.Errorf("lock %s: %w", filepath.Dir(in.Executable), err)
	}
	if lock == nil {
		return ErrBusy
	}
	defer lock.Close()

	name := AssetName(in.AssetPrefix, release.Version(), in.Platform)
	asset, ok := release.asset(name)
	if !ok {
		return fmt.Errorf("%w: %s", ErrNoAsset, name)
	}
	sumsAsset, ok := release.asset(checksumsName)
	if !ok {
		return fmt.Errorf("%w: the release has no %s", ErrChecksumMissing, checksumsName)
	}
	sums, err := downloadText(ctx, in.Client, sumsAsset.URL)
	if err != nil {
		return fmt.Errorf("download %s: %w", checksumsName, err)
	}
	expected, ok := findChecksum(sums, name)
	if !ok {
		return fmt.Errorf("%w: %s", ErrChecksumMissing, name)
	}

	archive, err := os.CreateTemp(in.DownloadDir, "backupload-update-*.tar.gz")
	if err != nil {
		return fmt.Errorf("create download file: %w", err)
	}
	defer os.Remove(archive.Name())
	digest, err := download(ctx, in.Client, asset.URL, archive, progress)
	if closeErr := archive.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("download %s: %w", name, err)
	}
	if digest != expected {
		return fmt.Errorf("%w: %s is %s, checksums.txt says %s", ErrChecksumMismatch, name, digest, expected)
	}

	// Stage next to the executable so the final rename stays on one filesystem.
	staging, err := os.MkdirTemp(filepath.Dir(in.Executable), ".backupload-update-")
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNotWritable, err)
	}
	defer os.RemoveAll(staging)
	newBinary := filepath.Join(staging, binaryName)
	if err := extractBinary(archive.Name(), newBinary); err != nil {
		return fmt.Errorf("extract %s: %w", name, err)
	}
	want := "backupload " + release.Version() + in.VersionSuffix
	if err := verifyBinary(ctx, newBinary, want); err != nil {
		return err
	}
	return replaceBinary(in.Executable, newBinary)
}

// findChecksum returns the digest for name from a sha256sum-style listing.
func findChecksum(listing, name string) (string, bool) {
	for _, line := range strings.Split(listing, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == name && len(fields[0]) == 64 {
			if _, err := hex.DecodeString(fields[0]); err == nil {
				return strings.ToLower(fields[0]), true
			}
		}
	}
	return "", false
}

func get(ctx context.Context, client *http.Client, rawURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("unexpected status %s", resp.Status)
	}
	return resp, nil
}

func downloadText(ctx context.Context, client *http.Client, rawURL string) (string, error) {
	resp, err := get(ctx, client, rawURL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return string(data), err
}

// download streams rawURL into out and returns its SHA-256.
func download(ctx context.Context, client *http.Client, rawURL string, out io.Writer, progress func(done, total int64)) (string, error) {
	resp, err := get(ctx, client, rawURL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	total := resp.ContentLength
	if total > maxArchiveSize {
		return "", fmt.Errorf("package is %d bytes, larger than the %d byte limit", total, maxArchiveSize)
	}
	hash := sha256.New()
	counter := &progressWriter{total: total, report: progress}
	n, err := io.Copy(io.MultiWriter(out, hash, counter), io.LimitReader(resp.Body, maxArchiveSize+1))
	if err != nil {
		return "", err
	}
	if n > maxArchiveSize {
		return "", fmt.Errorf("package exceeds %d bytes", maxArchiveSize)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

type progressWriter struct {
	done, total int64
	report      func(done, total int64)
}

func (w *progressWriter) Write(p []byte) (int, error) {
	w.done += int64(len(p))
	if w.report != nil {
		w.report(w.done, w.total)
	}
	return len(p), nil
}

// extractBinary writes the archive's top-level "backupload" file to dest.
func extractBinary(archivePath, dest string) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer file.Close()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer compressed.Close()
	reader := tar.NewReader(compressed)
	found := false
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if path.Clean(header.Name) != binaryName {
			continue
		}
		if found || header.Typeflag != tar.TypeReg || header.Size > maxExecutableSize {
			return fmt.Errorf("invalid %q entry in the package", binaryName)
		}
		if err := writeExecutable(reader, dest); err != nil {
			return err
		}
		found = true
	}
	if !found {
		return fmt.Errorf("the package contains no %q file", binaryName)
	}
	return nil
}

func writeExecutable(source io.Reader, dest string) error {
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		return err
	}
	header := make([]byte, 4)
	n, _ := io.ReadFull(source, header)
	if !isExecutableMagic(header[:n]) {
		out.Close()
		return errors.New("the packaged file is not an executable (expected ELF or Mach-O)")
	}
	_, err = io.Copy(out, io.MultiReader(bytes.NewReader(header[:n]), source))
	if err == nil {
		err = out.Sync() // the rename must never expose a partly written binary
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	return err
}

func isExecutableMagic(header []byte) bool {
	if len(header) < 4 {
		return false
	}
	switch {
	case bytes.Equal(header, []byte{0x7f, 'E', 'L', 'F'}),
		bytes.Equal(header, []byte{0xcf, 0xfa, 0xed, 0xfe}), // Mach-O 64-bit
		bytes.Equal(header, []byte{0xce, 0xfa, 0xed, 0xfe}), // Mach-O 32-bit
		bytes.Equal(header, []byte{0xca, 0xfe, 0xba, 0xbe}): // Mach-O universal
		return true
	}
	return false
}

// verifyBinary runs `<binary> version` and requires exactly want. This proves
// the binary starts on this machine (right architecture, not truncated) and
// is the expected version and flavour before it replaces the old one.
func verifyBinary(ctx context.Context, binary, want string) error {
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "version")
	cmd.WaitDelay = 5 * time.Second
	output, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("the new binary does not run on this machine: %w", err)
	}
	if got := strings.TrimSpace(string(output)); got != want {
		return fmt.Errorf("the new binary reports %q, expected %q", got, want)
	}
	return nil
}

// replaceBinary renames newBinary over executable, keeping its permissions.
// Running processes (e.g. a cron `backupload run`) keep the old file open
// and are not affected.
func replaceBinary(executable, newBinary string) error {
	info, err := os.Stat(executable)
	if err != nil {
		return fmt.Errorf("stat current executable: %w", err)
	}
	if err := os.Chmod(newBinary, info.Mode().Perm()|0o100); err != nil {
		return fmt.Errorf("set permissions on the new binary: %w", err)
	}
	if err := os.Rename(newBinary, executable); err != nil {
		return fmt.Errorf("install the new binary: %w", err)
	}
	if dir, err := os.Open(filepath.Dir(executable)); err == nil {
		_ = dir.Sync() // persist the rename before the restart
		_ = dir.Close()
	}
	return nil
}
