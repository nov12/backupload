package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/nov12/backupload/internal/selfupdate"
	"github.com/nov12/backupload/internal/service"
)

// updateSource is GitHub plus the running binary; tests replace it.
type updateSource interface {
	latest(ctx context.Context) (*selfupdate.Release, error)
	executable() (string, error)
	// installable says why release cannot replace the binary, or nil.
	installable(release *selfupdate.Release, executable string) error
	install(ctx context.Context, release *selfupdate.Release, executable string, progress func(done, total int64)) error
}

type githubUpdates struct{}

func (githubUpdates) latest(ctx context.Context) (*selfupdate.Release, error) {
	return selfupdate.FetchLatest(ctx, &http.Client{Timeout: 30 * time.Second}, selfupdate.DefaultRepo)
}

func (githubUpdates) executable() (string, error) { return selfupdate.Executable() }

func (githubUpdates) installable(release *selfupdate.Release, executable string) error {
	platform := selfupdate.CurrentPlatform()
	if name := selfupdate.AssetName(releaseAssetPrefix, release.Version(), platform); !release.HasAsset(name) {
		return fmt.Errorf("%w: %s (%s)", selfupdate.ErrNoAsset, name, platform)
	}
	return selfupdate.CheckInstallable(executable)
}

func (githubUpdates) install(ctx context.Context, release *selfupdate.Release, executable string, progress func(done, total int64)) error {
	installer := &selfupdate.Installer{
		Client:        &http.Client{Timeout: 15 * time.Minute},
		Executable:    executable,
		AssetPrefix:   releaseAssetPrefix,
		VersionSuffix: buildVariant,
		Platform:      selfupdate.CurrentPlatform(),
	}
	return installer.Install(ctx, release, progress)
}

func upgradeCommand() *command {
	return &command{
		name:    "upgrade",
		summary: "Upgrade this binary to the latest release from GitHub",
		details: `Downloads the package of this flavour and platform, checks it against the
release's checksums.txt, runs the new binary once and only then replaces this
one. Any failure leaves the installed binary untouched. A run in progress
keeps going with the old version; the next run uses the new one.

The binary's directory must be writable (run with sudo for /usr/local/bin).
api.github.com and github.com must be reachable; set HTTPS_PROXY if needed.
Read the "Upgrade notes" of the release first.`,
		setup: func(app *App, fs *flagSet, _ *globalOptions) func([]string) error {
			var check bool
			fs.boolVar(&check, "", "check", false, "Only report whether a newer release exists")
			return func([]string) error { return app.runUpgrade(check) }
		},
	}
}

func (app *App) runUpgrade(check bool) error {
	source := app.updates
	if source == nil {
		source = githubUpdates{}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	release, err := source.latest(ctx)
	if errors.Is(err, selfupdate.ErrNoRelease) {
		_, err = fmt.Fprintf(app.stdout, "backupload %s: no release has been published yet\n", version)
		return err
	}
	if err != nil {
		return fmt.Errorf("check for a new release: %w", err)
	}
	notes := "https://github.com/" + selfupdate.DefaultRepo + "/releases/tag/" + release.TagName
	if selfupdate.Compare(version, release.TagName) >= 0 {
		_, err = fmt.Fprintf(app.stdout, "backupload %s is up to date (latest release: %s)\n", version, release.TagName)
		return err
	}
	if check {
		_, err = fmt.Fprintf(app.stdout, "backupload %s is available (this is %s): %s\n", release.TagName, version, notes)
		return err
	}

	executable, err := source.executable()
	if err != nil {
		return err
	}
	if err := source.installable(release, executable); err != nil {
		if errors.Is(err, selfupdate.ErrNotWritable) {
			return fmt.Errorf("%w; run upgrade as a user who can write %s (e.g. with sudo)", err, filepath.Dir(executable))
		}
		if errors.Is(err, selfupdate.ErrContainer) {
			return fmt.Errorf("%w (release notes: %s)", err, notes)
		}
		return fmt.Errorf("cannot upgrade in place: %w; download %s by hand", err, notes)
	}

	fmt.Fprintf(app.stderr, "Upgrading %s from %s to %s ...\n", executable, version, release.TagName)
	lastStep := int64(-1)
	progress := func(done, total int64) {
		if total <= 0 {
			return
		}
		if step := done * 10 / total; step != lastStep {
			lastStep = step
			fmt.Fprintf(app.stderr, "  downloaded %d%%\n", step*10)
		}
	}
	if err := source.install(ctx, release, executable, progress); err != nil {
		return fmt.Errorf("upgrade failed, %s was left untouched: %w", executable, err)
	}
	fmt.Fprintf(app.stdout, "Upgraded to backupload %s. Release notes: %s\n", release.TagName, notes)
	if hint := app.webUIRestartHint(); hint != "" {
		fmt.Fprintln(app.stdout, hint)
	}
	return nil
}

// webUIRestartHint tells how to restart a web UI service installed by
// `service install`, which keeps running the old version until then.
func (app *App) webUIRestartHint() string {
	manager, err := service.New("auto", app.host().sys)
	if err != nil {
		return ""
	}
	components, err := manager.Status()
	if err != nil {
		return ""
	}
	for _, c := range components {
		if c.Name == service.ComponentWebUI && c.Managed && c.Active {
			return "The web UI service still runs the old version until it restarts: " + service.RestartWebUICommand(manager)
		}
	}
	return ""
}
