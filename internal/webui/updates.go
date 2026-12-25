//go:build webui

package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nov12/backupload/internal/selfupdate"
)

const (
	updateCheckInterval = 6 * time.Hour
	updateCheckTimeout  = 20 * time.Second
	manualCheckCooldown = 10 * time.Second
	installTimeout      = 15 * time.Minute
	upgradedNoticeFor   = 30 * time.Minute

	// The web UI upgrades to the webui flavour of a release.
	releaseAssetPrefix   = "backupload-webui"
	releaseVersionSuffix = " (webui)"
)

// Upgrade phases.
const (
	phaseIdle        = ""
	phaseDownloading = "downloading"
	phaseInstalling  = "installing" // reported once the download is complete
	phaseRestarting  = "restarting"
	phaseFailed      = "failed"
)

var (
	errUpdateRunning = errors.New("an upgrade is already in progress")
	errUpdateChanged = errors.New("the offered version has changed")
	errUpdateBlocked = errors.New("the release cannot be installed in place")
)

// updateSource is GitHub plus the local binary; tests replace it.
type updateSource interface {
	latest(ctx context.Context) (*selfupdate.Release, error)
	// installable returns why release cannot be installed in place, or nil.
	installable(release *selfupdate.Release) error
	install(ctx context.Context, release *selfupdate.Release, progress func(done, total int64)) error
	executable() string
}

type githubSource struct {
	checkClient *http.Client
	installer   *selfupdate.Installer
	exeErr      error
}

func newGitHubSource() *githubSource {
	exe, err := selfupdate.Executable()
	return &githubSource{
		checkClient: &http.Client{Timeout: updateCheckTimeout},
		installer: &selfupdate.Installer{
			Client:        &http.Client{Timeout: installTimeout},
			Executable:    exe,
			AssetPrefix:   releaseAssetPrefix,
			VersionSuffix: releaseVersionSuffix,
			Platform:      selfupdate.CurrentPlatform(),
		},
		exeErr: err,
	}
}

func (g *githubSource) latest(ctx context.Context) (*selfupdate.Release, error) {
	return selfupdate.FetchLatest(ctx, g.checkClient, selfupdate.DefaultRepo)
}

func (g *githubSource) installable(release *selfupdate.Release) error {
	if g.exeErr != nil {
		return g.exeErr
	}
	if name := selfupdate.AssetName(releaseAssetPrefix, release.Version(), g.installer.Platform); !release.HasAsset(name) {
		return fmt.Errorf("%w: %s (%s)", selfupdate.ErrNoAsset, name, g.installer.Platform)
	}
	return selfupdate.CheckInstallable(g.installer.Executable)
}

func (g *githubSource) install(ctx context.Context, release *selfupdate.Release, progress func(done, total int64)) error {
	return g.installer.Install(ctx, release, progress)
}

func (g *githubSource) executable() string { return g.installer.Executable }

// updater tracks the latest release and an upgrade in progress.
type updater struct {
	source  updateSource
	current string
	now     func() time.Time

	mu        sync.Mutex
	release   *selfupdate.Release // latest release; nil before a successful check or when none exists
	checkedAt time.Time
	checkErr  string
	// Why the newer release cannot be installed in place: the translation key
	// of a known reason (or "" for others) and the error itself.
	blockedKey    string
	blockedDetail string

	phase       string
	target      string
	done, total int64
	installErr  string

	upgradedFrom string
	upgradedAt   time.Time
}

func newUpdater(source updateSource, current string) *updater {
	return &updater{source: source, current: current, now: time.Now}
}

// loop checks right away and then every updateCheckInterval until ctx ends.
func (u *updater) loop(ctx context.Context, logf func(level, format string, args ...any)) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if err := u.check(ctx); err != nil && ctx.Err() == nil {
			logf("WARN", "web UI: update check failed: %v", err)
		}
		timer.Reset(updateCheckInterval)
	}
}

// checkNow is the manual "check for updates" button; it skips checks right after another.
func (u *updater) checkNow(ctx context.Context) error {
	u.mu.Lock()
	recent := !u.checkedAt.IsZero() && u.now().Sub(u.checkedAt) < manualCheckCooldown
	u.mu.Unlock()
	if recent {
		return nil
	}
	return u.check(ctx)
}

func (u *updater) check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, updateCheckTimeout)
	defer cancel()
	release, err := u.source.latest(ctx)
	var blocked error
	if err == nil && selfupdate.Compare(u.current, release.TagName) < 0 {
		blocked = u.source.installable(release)
	}

	u.mu.Lock()
	defer u.mu.Unlock()
	u.checkedAt = u.now()
	switch {
	case errors.Is(err, selfupdate.ErrNoRelease):
		u.release, u.checkErr, u.blockedKey, u.blockedDetail = nil, "", "", ""
		return nil
	case err != nil:
		u.checkErr = err.Error() // keep showing a release found earlier
		return err
	}
	u.release, u.checkErr = release, ""
	u.blockedKey, u.blockedDetail = "", ""
	if blocked != nil {
		u.blockedKey, u.blockedDetail = blockedReasonKey(blocked), blocked.Error()
	}
	return nil
}

// blockedContainer explains the container image, where there is nothing to
// download by hand either.
const blockedContainer = "update.blocked.container"

// blockedReasonKey is the translation key explaining err, or "" when the
// error has no translation and is shown as is.
func blockedReasonKey(err error) string {
	switch {
	case errors.Is(err, selfupdate.ErrContainer):
		return blockedContainer
	case errors.Is(err, selfupdate.ErrUnsupported):
		return "update.blocked.unsupported"
	case errors.Is(err, selfupdate.ErrNotWritable):
		return "update.blocked.not_writable"
	case errors.Is(err, selfupdate.ErrNoAsset):
		return "update.blocked.no_asset"
	case errors.Is(err, selfupdate.ErrExecutableGone):
		return "update.blocked.exe_gone"
	}
	return ""
}

// blockedReason explains in loc's language why the release cannot be
// installed in place, or returns "" when it can. Callers hold u.mu.
func (u *updater) blockedReason(loc *locale) string {
	switch {
	case u.blockedKey != "":
		return loc.T(u.blockedKey)
	case u.blockedDetail != "":
		return u.blockedDetail
	}
	return ""
}

// newer returns the latest release if it is newer than the running version.
// Callers hold u.mu.
func (u *updater) newer() *selfupdate.Release {
	if u.release != nil && selfupdate.Compare(u.current, u.release.TagName) < 0 {
		return u.release
	}
	return nil
}

func (u *updater) busy() bool {
	return u.phase == phaseDownloading || u.phase == phaseRestarting
}

// begin reserves an upgrade to tag (the version the user saw in the banner).
func (u *updater) begin(tag string) (*selfupdate.Release, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.busy() {
		return nil, errUpdateRunning
	}
	release := u.newer()
	if release == nil || release.TagName != tag {
		return nil, errUpdateChanged
	}
	if u.blockedDetail != "" {
		return nil, errUpdateBlocked
	}
	u.phase, u.target, u.done, u.total, u.installErr = phaseDownloading, release.TagName, 0, -1, ""
	return release, nil
}

// abandon undoes begin when the upgrade could not start.
func (u *updater) abandon() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.phase = phaseIdle
}

func (u *updater) progress(done, total int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.done, u.total = done, total
}

func (u *updater) failed(err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.phase, u.installErr = phaseFailed, err.Error()
}

func (u *updater) restarting() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.phase = phaseRestarting
}

// noteUpgraded records that this process was started by an upgrade from `from`.
func (u *updater) noteUpgraded(from string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if selfupdate.Compare(from, u.current) != 0 {
		u.upgradedFrom, u.upgradedAt = from, u.now()
	}
}

// publicPhase reports "installing" once the whole package is downloaded.
func (u *updater) publicPhase() string {
	if u.phase == phaseDownloading && u.total > 0 && u.done >= u.total {
		return phaseInstalling
	}
	return u.phase
}

// progressText describes a running upgrade. Callers hold u.mu.
func (u *updater) progressText(loc *locale) string {
	switch u.publicPhase() {
	case phaseDownloading:
		if u.done == 0 {
			return loc.T("update.progress.starting", u.target)
		}
		if u.total > 0 {
			return loc.T("update.progress.downloading_pct", u.target, int(u.done*100/u.total))
		}
		return loc.T("update.progress.downloading_bytes", u.target, humanBytes(u.done))
	case phaseInstalling:
		return loc.T("update.progress.installing", u.target)
	case phaseRestarting:
		return loc.T("update.progress.restarting", u.target)
	}
	return ""
}

// updateView is what the banner and the footer show, in one language.
type updateView struct {
	Current       string
	Latest        string // newer release tag, "" when up to date
	ReleaseURL    string
	Blocked       string // translated reason the upgrade cannot run in place
	BlockedDetail string
	Download      bool // blocked, but the release's package can replace the binary by hand
	Phase         string
	Target        string
	ProgressText  string
	Error         string
	UpgradedFrom  string
	CurrentURL    string
	CheckedAt     time.Time
	CheckErr      string
	CheckText     string // summary of the last check for the footer
}

func releaseURL(tag string) string {
	return "https://github.com/" + selfupdate.DefaultRepo + "/releases/tag/" + url.PathEscape(tag)
}

func (u *updater) view(loc *locale) updateView {
	u.mu.Lock()
	defer u.mu.Unlock()
	v := updateView{
		Current: u.current, Blocked: u.blockedReason(loc), BlockedDetail: u.blockedDetail,
		Phase: u.publicPhase(), Target: u.target, ProgressText: u.progressText(loc), Error: u.installErr,
		CheckedAt: u.checkedAt, CheckErr: u.checkErr,
	}
	v.Download = v.Blocked != "" && u.blockedKey != blockedContainer
	if release := u.newer(); release != nil {
		v.Latest, v.ReleaseURL = release.TagName, releaseURL(release.TagName)
	}
	if u.upgradedFrom != "" && u.now().Sub(u.upgradedAt) < upgradedNoticeFor {
		v.UpgradedFrom, v.CurrentURL = u.upgradedFrom, releaseURL("v"+strings.TrimPrefix(u.current, "v"))
	}
	switch {
	case v.CheckErr != "":
		v.CheckText = loc.T("update.check.failed")
	case v.CheckedAt.IsZero():
		v.CheckText = loc.T("update.check.never")
	case v.Latest != "":
		v.CheckText = loc.T("update.check.available", v.Latest)
	default:
		v.CheckText = loc.T("update.check.latest", loc.ago(v.CheckedAt))
	}
	return v
}

// Banner reports whether the update banner is shown at all.
func (v updateView) Banner() bool {
	return v.Phase != phaseIdle || v.Latest != "" || v.UpgradedFrom != ""
}

// InProgress reports a running upgrade; the page then polls /update/status.
func (v updateView) InProgress() bool {
	return v.Phase == phaseDownloading || v.Phase == phaseInstalling || v.Phase == phaseRestarting
}

// CanRetry reports whether a failed upgrade can be started again from the banner.
func (v updateView) CanRetry() bool {
	return v.Phase == phaseFailed && v.Latest == v.Target && v.Blocked == ""
}

// updateStatus is the JSON polled by the banner while an upgrade runs.
type updateStatus struct {
	Current string `json:"current"`
	Phase   string `json:"phase"`
	Target  string `json:"target"`
	Text    string `json:"text"`
}

func (s *Server) handleUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if s.updates == nil {
		http.NotFound(w, r)
		return
	}
	s.updates.mu.Lock()
	status := updateStatus{Current: s.updates.current, Phase: s.updates.publicPhase(), Target: s.updates.target, Text: s.updates.progressText(s.loc(r))}
	s.updates.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Accept-Language, Cookie")
	_ = json.NewEncoder(w).Encode(status)
}

func (s *Server) handleCheckUpdate(w http.ResponseWriter, r *http.Request) {
	if s.updates == nil {
		s.handleNotFound(w, r)
		return
	}
	if err := s.updates.checkNow(r.Context()); err != nil {
		s.logf("WARN", "web UI: update check failed: %v", err)
	}
	http.Redirect(w, r, safeNext(r.PostFormValue("next")), http.StatusSeeOther)
}

func (s *Server) handleStartUpdate(w http.ResponseWriter, r *http.Request) {
	if s.updates == nil {
		s.handleNotFound(w, r)
		return
	}
	loc := s.loc(r)
	release, err := s.updates.begin(r.PostFormValue("version"))
	if err != nil {
		message := loc.T("error.upgrade.changed")
		switch {
		case errors.Is(err, errUpdateRunning):
			message = loc.T("error.upgrade.running")
		case errors.Is(err, errUpdateBlocked):
			message = loc.T("update.blocked", s.updates.view(loc).Blocked)
		}
		s.renderError(w, r, http.StatusConflict, loc.T("error.upgrade.heading"), message)
		return
	}
	if err := s.jobs.pause(); err != nil {
		s.updates.abandon()
		s.renderError(w, r, http.StatusConflict, loc.T("error.upgrade_busy.heading"), loc.T("error.upgrade_busy.message"))
		return
	}
	s.logf("INFO", "web UI: user %q started the upgrade from %s to %s", currentSession(r).user, s.opts.Version, release.TagName)
	go s.installUpdate(release)
	http.Redirect(w, r, safeNext(r.PostFormValue("next")), http.StatusSeeOther)
}

// installUpdate downloads and installs release, then asks ListenAndServe to
// restart into it. On failure the banner shows the error and runs resume.
func (s *Server) installUpdate(release *selfupdate.Release) {
	ctx, cancel := context.WithTimeout(s.lifetime, installTimeout)
	defer cancel()
	if err := s.updates.source.install(ctx, release, s.updates.progress); err != nil {
		s.updates.failed(err)
		s.jobs.resume()
		s.logf("ERROR", "web UI: upgrade to %s failed: %v", release.TagName, err)
		return
	}
	s.logf("INFO", "web UI: installed %s into %s; restarting", release.TagName, filepath.Clean(s.updates.source.executable()))
	s.updates.restarting()
	s.restartOnce.Do(func() { close(s.restartCh) })
}
