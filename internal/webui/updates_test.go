//go:build webui

package webui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nov12/backupload/internal/config"
	"github.com/nov12/backupload/internal/selfupdate"
)

// fakeSource scripts GitHub and the installer.
type fakeSource struct {
	mu         sync.Mutex
	release    *selfupdate.Release
	latestErr  error
	blocked    error
	installErr error
	gate       chan struct{} // if set, install waits for it to close
	checks     int
	installs   []string
}

func (f *fakeSource) latest(context.Context) (*selfupdate.Release, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks++
	return f.release, f.latestErr
}

func (f *fakeSource) installable(*selfupdate.Release) error { return f.blocked }

func (f *fakeSource) install(ctx context.Context, release *selfupdate.Release, progress func(done, total int64)) error {
	f.mu.Lock()
	f.installs = append(f.installs, release.TagName)
	gate := f.gate
	f.mu.Unlock()
	progress(50, 100)
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	progress(100, 100)
	return f.installErr
}

func (f *fakeSource) executable() string { return "/opt/backupload/backupload" }

func (f *fakeSource) installCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.installs)
}

// withUpdates installs a fake source on the server, running version 0.1.0,
// and performs one check.
func withUpdates(t *testing.T, ts *testServer, source *fakeSource) {
	t.Helper()
	ts.srv.updates = newUpdater(source, "0.1.0")
	_ = ts.srv.updates.check(context.Background())
}

func release(tag string) *selfupdate.Release { return &selfupdate.Release{TagName: tag} }

func (ts *testServer) startUpgrade(version string) (*http.Response, string) {
	ts.t.Helper()
	return ts.post("/update", url.Values{"version": {version}, "next": {"/config"}, csrfField: {ts.csrf()}}, nil)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (ts *testServer) updateStatus() updateStatus {
	ts.t.Helper()
	resp, body := ts.get("/update/status")
	if resp.StatusCode != http.StatusOK {
		ts.t.Fatalf("/update/status: %d", resp.StatusCode)
	}
	var status updateStatus
	if err := json.Unmarshal([]byte(body), &status); err != nil {
		ts.t.Fatal(err)
	}
	return status
}

func TestUpdateBannerOffersNewRelease(t *testing.T) {
	ts := newTestServer(t, "")
	withUpdates(t, ts, &fakeSource{release: release("v0.2.0")})
	ts.login()
	_, body := ts.get("/")
	for _, want := range []string{"New version <strong>v0.2.0</strong> is available", `action="/update"`, `name="version" value="v0.2.0"`,
		"https://github.com/nov12/backupload/releases/tag/v0.2.0", `data-dismiss-key="available-v0.2.0"`, "New version v0.2.0"} {
		if !strings.Contains(body, want) {
			t.Fatalf("overview is missing %q", want)
		}
	}
	// Logged-out pages never show it.
	if _, body := newTestServer(t, "").get("/login"); strings.Contains(body, "update-banner") || strings.Contains(body, "Check for updates") {
		t.Fatal("the login page must not show update information")
	}
}

func TestNoBannerWhenUpToDate(t *testing.T) {
	cases := map[string]*fakeSource{
		"same version":   {release: release("v0.1.0")},
		"older release":  {release: release("v0.0.9")},
		"no release yet": {latestErr: selfupdate.ErrNoRelease},
	}
	for name, source := range cases {
		ts := newTestServer(t, "")
		withUpdates(t, ts, source)
		ts.login()
		_, body := ts.get("/")
		if strings.Contains(body, "update-banner") {
			t.Fatalf("%s: unexpected banner", name)
		}
		if !strings.Contains(body, "Up to date (checked just now)") {
			t.Fatalf("%s: footer should say up to date", name)
		}
	}
}

func TestCheckFailureKeepsKnownRelease(t *testing.T) {
	ts := newTestServer(t, "")
	source := &fakeSource{release: release("v0.2.0")}
	withUpdates(t, ts, source)
	source.latestErr = errors.New("dial tcp: network unreachable")
	ts.srv.updates.checkedAt = time.Time{} // bypass the manual-check cooldown
	ts.login()
	ts.post("/update/check", url.Values{"next": {"/jobs"}, csrfField: {ts.csrf()}}, nil)
	_, body := ts.get("/")
	if !strings.Contains(body, "Update check failed") || !strings.Contains(body, "network unreachable") {
		t.Fatal("the footer must show the failed check and its reason")
	}
	if !strings.Contains(body, "is available") {
		t.Fatal("a release found earlier must stay visible after a failed check")
	}
}

func TestManualCheckRedirectsBackAndHasCooldown(t *testing.T) {
	ts := newTestServer(t, "")
	source := &fakeSource{release: release("v0.1.0")}
	ts.srv.updates = newUpdater(source, "0.1.0")
	ts.login()
	token := ts.csrf()
	resp, _ := ts.post("/update/check", url.Values{"next": {"/tasks/docs"}, csrfField: {token}}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/tasks/docs" {
		t.Fatalf("check: %d -> %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	ts.post("/update/check", url.Values{csrfField: {token}}, nil)
	if source.checks != 1 {
		t.Fatalf("a second click right after a check must not query GitHub again: %d checks", source.checks)
	}
	if resp, _ := ts.post("/update/check", url.Values{"next": {"https://evil.example"}}, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("check without CSRF token: %d", resp.StatusCode)
	}
}

func TestBlockedUpgradeExplainsWhy(t *testing.T) {
	ts := newTestServer(t, "")
	withUpdates(t, ts, &fakeSource{release: release("v0.2.0"), blocked: selfupdate.ErrNotWritable})
	ts.login()
	_, body := ts.get("/")
	if !strings.Contains(body, "Cannot upgrade in place: the program&#39;s directory is not writable") || !strings.Contains(body, "Download ↗") || strings.Contains(body, `action="/update"`) {
		t.Fatal("a blocked upgrade must explain why and offer a download link instead of the button")
	}
	if resp, _ := ts.startUpgrade("v0.2.0"); resp.StatusCode != http.StatusConflict {
		t.Fatalf("POST /update while blocked: %d", resp.StatusCode)
	}
}

// The container image is upgraded by pulling a new one: nothing to download.
func TestContainerImageIsNotUpgradedInPlace(t *testing.T) {
	ts := newTestServer(t, "")
	withUpdates(t, ts, &fakeSource{release: release("v0.2.0"), blocked: selfupdate.ErrContainer})
	ts.login()
	_, body := ts.get("/")
	if !strings.Contains(body, "pull the new image") || !strings.Contains(body, "Release notes ↗") || strings.Contains(body, "Download ↗") || strings.Contains(body, `action="/update"`) {
		t.Fatal("in a container the banner must say to pull the image, without download link or upgrade button")
	}
}

func TestUpgradeInstallsAndRequestsRestart(t *testing.T) {
	ts := newTestServer(t, "")
	gate := make(chan struct{})
	source := &fakeSource{release: release("v0.2.0"), gate: gate}
	withUpdates(t, ts, source)
	ts.login()

	if resp, _ := ts.post("/update", url.Values{"version": {"v0.2.0"}}, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /update without CSRF token: %d", resp.StatusCode)
	}
	if resp, _ := ts.startUpgrade("v0.3.0"); resp.StatusCode != http.StatusConflict {
		t.Fatalf("a version other than the offered one must be refused: %d", resp.StatusCode)
	}

	resp, _ := ts.startUpgrade("v0.2.0")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/config" {
		t.Fatalf("start: %d -> %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	waitFor(t, "the download to start", func() bool { return ts.updateStatus().Text == "Downloading v0.2.0… 50%" })
	_, body := ts.get("/")
	if !strings.Contains(body, `data-update-phase="downloading"`) || !strings.Contains(body, "Downloading v0.2.0… 50%") {
		t.Fatal("the banner must show the download progress")
	}
	if resp, _ := ts.startUpgrade("v0.2.0"); resp.StatusCode != http.StatusConflict {
		t.Fatalf("a second upgrade while one runs: %d", resp.StatusCode)
	}
	if resp, body := ts.post("/jobs", url.Values{"task": {"docs"}, csrfField: {ts.csrf()}}, nil); resp.StatusCode != http.StatusConflict || !strings.Contains(body, "upgrading itself") {
		t.Fatalf("runs must be refused during an upgrade: %d", resp.StatusCode)
	}

	close(gate)
	select {
	case <-ts.srv.restartCh:
	case <-time.After(5 * time.Second):
		t.Fatal("no restart was requested after the install")
	}
	if status := ts.updateStatus(); status.Phase != phaseRestarting || status.Current != "0.1.0" || status.Target != "v0.2.0" {
		t.Fatalf("status after install: %+v", status)
	}
	if source.installCount() != 1 {
		t.Fatalf("install called %d times", source.installCount())
	}
}

func TestFailedUpgradeShowsErrorAndResumesRuns(t *testing.T) {
	ts := newTestServer(t, "")
	withUpdates(t, ts, &fakeSource{release: release("v0.2.0"), installErr: errors.New("package checksum mismatch")})
	ts.login()
	ts.startUpgrade("v0.2.0")
	waitFor(t, "the upgrade to fail", func() bool { return ts.updateStatus().Phase == phaseFailed })

	_, body := ts.get("/")
	if !strings.Contains(body, "Upgrade to <strong>v0.2.0</strong> failed") || !strings.Contains(body, "package checksum mismatch") || !strings.Contains(body, ">Retry</button>") {
		t.Fatal("the banner must show the failure, its reason and a retry button")
	}
	select {
	case <-ts.srv.restartCh:
		t.Fatal("a failed upgrade must not restart the server")
	default:
	}
	ts.srv.jobs.run = func(context.Context, config.Config, *job, io.Writer) error { return nil }
	if resp, _ := ts.post("/jobs", url.Values{"task": {"docs"}, csrfField: {ts.csrf()}}, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("runs must work again after a failed upgrade: %d", resp.StatusCode)
	}
}

func TestUpgradeWaitsForRunningJob(t *testing.T) {
	ts := newTestServer(t, "")
	source := &fakeSource{release: release("v0.2.0")}
	withUpdates(t, ts, source)
	started := make(chan struct{})
	ts.srv.jobs.run = func(ctx context.Context, _ config.Config, _ *job, _ io.Writer) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	ts.login()
	ts.post("/jobs", url.Values{"task": {"docs"}, csrfField: {ts.csrf()}}, nil)
	<-started

	resp, body := ts.startUpgrade("v0.2.0")
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, "Cannot upgrade right now") {
		t.Fatalf("upgrade during a run: %d", resp.StatusCode)
	}
	if source.installCount() != 0 || ts.updateStatus().Phase != phaseIdle {
		t.Fatal("a refused upgrade must leave no trace")
	}
	if _, body := ts.get("/"); !strings.Contains(body, `action="/update"`) {
		t.Fatal("the upgrade button must still be offered")
	}
}

func TestUpdateChecksCanBeDisabled(t *testing.T) {
	off := false
	ts := newTestServer(t, "", func(o *Options) { o.Settings.CheckUpdate = &off })
	if ts.srv.updates != nil {
		t.Fatal("check_update = false must not create an updater")
	}
	ts.login()
	if _, body := ts.get("/"); strings.Contains(body, "Check for updates") {
		t.Fatal("no update UI when checks are disabled")
	}
	if resp, _ := ts.post("/update/check", url.Values{csrfField: {ts.csrf()}}, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("/update/check when disabled: %d", resp.StatusCode)
	}
}

// After the restart the new process takes over the login sessions, so the
// browser stays logged in, and shows that the upgrade succeeded.
func TestHandoffKeepsSessionsAcrossRestart(t *testing.T) {
	old := newTestServer(t, "")
	old.login()
	path, err := writeHandoff(Handoff{From: "0.1.0", Sessions: old.srv.sessions.export()})
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("handoff file must be private: %v %v", info, err)
	}
	data, _ := os.ReadFile(path)
	for _, cookie := range old.client.Jar.Cookies(mustURL(t, old.http.URL)) {
		if strings.Contains(string(data), cookie.Value) {
			t.Fatal("the handoff file must not contain raw session tokens")
		}
	}

	handoff, err := ReadHandoff(path)
	if err != nil {
		t.Fatalf("ReadHandoff: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the handoff file must be deleted once read")
	}
	upgraded := newTestServer(t, "", func(o *Options) { o.Handoff = handoff })
	upgraded.srv.updates = newUpdater(&fakeSource{release: release("v0.2.0")}, "0.2.0")
	upgraded.srv.updates.noteUpgraded(handoff.From)
	upgraded.client.Jar = old.client.Jar // same browser

	resp, body := upgraded.get("/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the old session must be valid after the restart, got %d", resp.StatusCode)
	}
	if !strings.Contains(body, "Upgraded to <strong>0.2.0</strong> (from 0.1.0)") {
		t.Fatal("the new process must announce the finished upgrade")
	}
	// The CSRF token carried over too: forms rendered before the restart still work.
	if resp, _ := upgraded.post("/logout", url.Values{csrfField: {old.csrf()}}, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("logout with the carried-over CSRF token: %d", resp.StatusCode)
	}
}

func TestReadHandoffRejectsForeignFiles(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "backupload-handoff-x.json")
	_ = os.WriteFile(outside, []byte(`{"from":"0.1.0"}`), 0o600)
	if _, err := ReadHandoff(outside); err == nil {
		t.Fatal("a file outside the temp directory must be ignored")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("a foreign file must not be deleted")
	}

	public, err := os.CreateTemp("", handoffPrefix+"*.json")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = public.WriteString(`{"from":"0.1.0"}`)
	public.Close()
	_ = os.Chmod(public.Name(), 0o644)
	defer os.Remove(public.Name())
	if _, err := ReadHandoff(public.Name()); err == nil {
		t.Fatal("a handoff file readable by others must be ignored")
	}
}

func TestRestoreDropsOtherUsersAndExpiredSessions(t *testing.T) {
	store := newSessionStore(time.Hour)
	future := time.Now().Add(time.Hour)
	key := strings.Repeat("a", 64)
	records := []handoffSession{
		{Key: key, User: "admin", CSRF: "c", Expires: future},
		{Key: strings.Repeat("b", 64), User: "someone-else", CSRF: "c", Expires: future},
		{Key: strings.Repeat("c", 64), User: "admin", CSRF: "c", Expires: time.Now().Add(-time.Minute)},
		{Key: "short", User: "admin", CSRF: "c", Expires: future},
	}
	if n := store.restore(records, "admin"); n != 1 {
		t.Fatalf("restored %d sessions, want 1", n)
	}
}

// ListenAndServe shuts down and hands back a restart request with the
// sessions once an upgrade is installed.
func TestListenAndServeReturnsRestartRequest(t *testing.T) {
	ts := newTestServer(t, "")
	source := &fakeSource{release: release("v0.2.0")}
	withUpdates(t, ts, source)
	ts.login()
	ts.srv.sessions.create("admin")

	done := make(chan error, 1)
	go func() { done <- ts.srv.ListenAndServe(context.Background()) }()
	release, err := ts.srv.updates.begin("v0.2.0")
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.srv.jobs.pause(); err != nil {
		t.Fatal(err)
	}
	go ts.srv.installUpdate(release)

	var result error
	select {
	case result = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("ListenAndServe did not return after the install")
	}
	var restart *RestartRequest
	if !errors.As(result, &restart) || restart.Executable != "/opt/backupload/backupload" || restart.Handoff == "" {
		t.Fatalf("expected a restart request, got %v", result)
	}
	handoff, err := ReadHandoff(restart.Handoff)
	if err != nil || handoff.From != ts.srv.opts.Version || len(handoff.Sessions) != 2 {
		t.Fatalf("handoff: %+v %v", handoff, err)
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
