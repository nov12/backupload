package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/nov12/backupload/internal/config"
	"github.com/nov12/backupload/internal/container"
	"github.com/nov12/backupload/internal/service"
)

// serviceHost is the machine `service` works on; tests replace it.
type serviceHost struct {
	sys        service.System
	executable func() (string, error)
	isRoot     func() bool
}

func (app *App) host() *serviceHost {
	if app.services != nil {
		return app.services
	}
	return &serviceHost{
		sys:        service.Host(),
		executable: invokedExecutable,
		isRoot:     func() bool { return os.Geteuid() == 0 },
	}
}

// invokedExecutable is the path this binary was started as, when it leads to
// the running file: os.Executable resolves symlinks, but a service should
// run /usr/local/bin/backupload, not the versioned file it links to.
func invokedExecutable() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	invoked := os.Args[0]
	if !strings.Contains(invoked, string(filepath.Separator)) {
		if invoked, err = exec.LookPath(invoked); err != nil {
			return executable, nil
		}
	}
	if invoked, err = filepath.Abs(invoked); err != nil {
		return executable, nil
	}
	resolved, err := filepath.EvalSymlinks(invoked)
	target, err2 := filepath.EvalSymlinks(executable)
	if err == nil && err2 == nil && resolved == target {
		return invoked, nil
	}
	return executable, nil
}

const (
	defaultRunTime      = "03:30"
	defaultSyncInterval = "5m"
)

func serviceCommand() *command {
	return &command{
		name:    "service",
		summary: "Install, remove or inspect the scheduled runs and the web UI service",
		sub:     []*command{serviceInstallCommand(), serviceUninstallCommand(), serviceStatusCommand()},
	}
}

type serviceInstallOptions struct {
	at         string
	syncEvery  string
	noSchedule bool
	noWebUI    bool
	user       string
	tz         string
	manager    string
	print      bool
	force      bool
}

func serviceInstallCommand() *command {
	return &command{
		name:    "install",
		summary: "Schedule a daily run and frequent syncs, and start the web UI at boot (backupload-webui with [webui] set up)",
		config:  true,
		details: `Uses systemd (a timer and services in /etc/systemd/system) or, on OpenWrt,
cron (/etc/crontabs) and procd (/etc/init.d/backupload). Run it again to
change the times or what is installed: components left out (--no-schedule,
--no-webui, or a [webui] section that is no longer complete) are removed.
When a task has mode = "sync", 'run --mode sync' is scheduled as well, every
5 minutes unless --sync-every says otherwise; run service install again after
adding the first such task or removing the last one.
uninstall removes everything it installed. Files it did not write are only
replaced with --force; configuration, state and the binary are never touched.

The service runs this binary with the absolute path of the config file, so
install the binary first (e.g. to /usr/local/bin, or /opt/backupload for
in-place upgrades of the web UI).

On Synology, QNAP, TrueNAS, Unraid, pfSense and other systems whose own
interface manages scheduled tasks, use --print and enter the commands there.

Examples:
  sudo backupload -c /etc/backupload/config.toml service install
  sudo backupload -c /etc/backupload/config.toml service install --at 01:00,13:00
  sudo backupload -c /etc/backupload/config.toml service install --sync-every 1m
  backupload -c /volume1/backupload/config.toml service install --print --init cron`,
		setup: func(app *App, fs *flagSet, opts *globalOptions) func([]string) error {
			var o serviceInstallOptions
			fs.stringVar(&o.at, "", "at", "<HH:MM,...>", defaultRunTime, "Daily run times (default "+defaultRunTime+")")
			fs.stringVar(&o.syncEvery, "", "sync-every", "<duration>", "", "How often to run tasks with mode = \"sync\", e.g. 1m or 1h; 0: only with the daily run (default "+defaultSyncInterval+")")
			fs.boolVar(&o.noSchedule, "", "no-schedule", false, "Do not schedule runs or syncs")
			fs.boolVar(&o.noWebUI, "", "no-webui", false, "Do not install the web UI service")
			fs.stringVar(&o.user, "", "user", "<name>", "", "Run as this user instead of root; it must be able to read the sources")
			fs.stringVar(&o.tz, "", "tz", "<zone>", "", "Time zone, e.g. Asia/Shanghai (default: the system's; on OpenWrt its zone name)")
			fs.stringVar(&o.manager, "", "init", "<name>", "auto", "Service manager: auto, "+strings.Join(service.Names, ", ")+" (cron only with --print)")
			fs.boolVar(&o.print, "", "print", false, "Only print the files and commands, change nothing")
			fs.boolVar(&o.force, "", "force", false, "Replace files not written by service install, and allow a binary in a temporary directory")
			return func([]string) error { return app.runServiceInstall(opts.config, o) }
		},
	}
}

func (app *App) runServiceInstall(configPath string, o serviceInstallOptions) error {
	host := app.host()
	loaded, err := app.loadConfig(configPath)
	if err != nil {
		return err
	}
	binary, err := host.executable()
	if err != nil {
		return fmt.Errorf("locate this binary: %w", err)
	}
	if inTempDir(binary) && o.print {
		fmt.Fprintf(app.stderr, "WARNING: %s is in a temporary directory; install the binary first and print again with that one\n", binary)
	}
	if inTempDir(binary) && !o.force && !o.print {
		return fmt.Errorf("the service would run %s, which is in a temporary directory and may vanish (e.g. at reboot); "+
			"install the binary first, e.g. to /usr/local/bin, and run service install with that one (or use --force)", binary)
	}

	if loaded.LegacyPaths {
		// The service starts in another directory, where these relative
		// paths point elsewhere: it would start over with an empty state
		// and leave the pending archives of the current one behind.
		return fmt.Errorf("the config file is in compatibility mode (see the warning above): its relative paths are resolved "+
			"against the current directory %s, but a service starts elsewhere and would use other files. "+
			"Set absolute paths in %s, or move the files next to it, then run service install again", loaded.PathBase, loaded.Path)
	}

	spec := service.Spec{Binary: binary, Config: loaded.Path, User: o.user, TZ: o.tz}
	if !o.noSchedule {
		if spec.Times, err = service.ParseTimes(o.at); err != nil {
			return &usageError{command: "service install", err: fmt.Errorf("--at: %w", err)}
		}
	}
	if o.syncEvery != "" {
		if o.noSchedule {
			return usageErrorf("service install", "use either --sync-every or --no-schedule, not both")
		}
		if spec.SyncEvery, err = service.ParseInterval(o.syncEvery); err != nil {
			return &usageError{command: "service install", err: fmt.Errorf("--sync-every: %w", err)}
		}
		if spec.SyncEvery > 0 && !config.HasSyncTasks(loaded) {
			return fmt.Errorf("--sync-every: no enabled task in %s has mode = \"sync\"", loaded.Path)
		}
	} else if !o.noSchedule && config.HasSyncTasks(loaded) {
		if spec.SyncEvery, err = service.ParseInterval(defaultSyncInterval); err != nil {
			return err
		}
	}
	if spec.User != "" && !service.ValidUser(spec.User) {
		return usageErrorf("service install", "--user %q is not a user name", spec.User)
	}
	if spec.TZ != "" && !service.ValidZone(spec.TZ) {
		return usageErrorf("service install", "--tz %q is not a time zone name such as Asia/Shanghai or Europe/Berlin", spec.TZ)
	}
	if !o.noWebUI {
		switch problem := webUIServiceProblem(loaded); {
		case problem == nil:
			spec.WebUI = true
		case buildVariant != "": // the webui flavour, with an incomplete [webui]
			fmt.Fprintf(app.stderr, "WARNING: not installing the web UI service (one installed before is removed): %v. Fix [webui] and run service install again, or pass --no-webui.\n", problem)
		}
	}
	if o.noSchedule && !spec.WebUI {
		return errors.New("nothing to install: no schedule (--no-schedule) and no web UI service")
	}

	manager, err := service.New(o.manager, host.sys)
	if errors.Is(err, service.ErrNoManager) {
		if container.Image() {
			return errors.New("the container needs no service: its default command, backupload daemon, does the scheduled runs and serves the web UI")
		}
		return fmt.Errorf("%w; use --print --init cron to see what to set up by hand", err)
	}
	if err != nil {
		return &usageError{command: "service install", err: err}
	}
	spec = manager.Defaults(spec)
	if err := service.CheckSpec(manager, spec); err != nil {
		return fmt.Errorf("cannot install the services: %w", err)
	}
	plan := manager.Plan(spec)

	if o.print {
		return app.printServicePlan(manager, plan)
	}
	if !host.isRoot() {
		return fmt.Errorf("service install needs root; run: sudo %s -c %s service install", quote(binary), quote(loaded.Path))
	}
	removed, err := manager.Install(spec, o.force)
	for _, path := range removed {
		fmt.Fprintf(app.stdout, "removed %s (left out of this install)\n", path)
	}
	if err != nil {
		return err
	}
	for _, f := range plan.Files {
		fmt.Fprintf(app.stdout, "wrote %s\n", f.Path)
	}
	if len(spec.Times) > 0 {
		zone := spec.TZ
		if zone == "" {
			zone = "system time zone"
		}
		fmt.Fprintf(app.stdout, "Scheduled: %s -c %s run, daily at %s (%s)\n", binary, loaded.Path, strings.Join(spec.Times, ", "), zone)
	}
	if spec.SyncEvery > 0 {
		fmt.Fprintf(app.stdout, "Sync: %s -c %s run --mode sync, every %s\n", binary, loaded.Path, service.FormatInterval(spec.SyncEvery))
	}
	if spec.WebUI {
		fmt.Fprintf(app.stdout, "Web UI: %s -c %s serve, started at boot, listening on %s\n", binary, loaded.Path, loaded.WebUI.Listen)
	}
	if spec.User != "" {
		fmt.Fprintf(app.stdout, "User %s must be able to read %s and the sources, and to write %s.\n", spec.User, loaded.Path, loaded.Global.WorkDir)
	}
	fmt.Fprintln(app.stdout, "Check it with: backupload service status")
	return nil
}

func (app *App) printServicePlan(manager service.Manager, plan service.Plan) error {
	fmt.Fprintf(app.stdout, "# Service manager: %s\n", manager.Name())
	for _, f := range plan.Files {
		switch {
		case f.Crontab:
			fmt.Fprintf(app.stdout, "\n# Lines for %s:\n%s", f.Path, f.Content)
		case f.Mode != 0:
			fmt.Fprintf(app.stdout, "\n# File %s (mode %04o):\n%s", f.Path, f.Mode, f.Content)
		default:
			fmt.Fprintf(app.stdout, "\n# %s:\n%s", f.Path, f.Content)
		}
	}
	if len(plan.Commands) > 0 {
		fmt.Fprintln(app.stdout, "\n# Then run:")
		for _, command := range plan.Commands {
			fmt.Fprintln(app.stdout, strings.Join(command, " "))
		}
	}
	return nil
}

// inTempDir reports whether path is below a temporary directory.
func inTempDir(path string) bool {
	for _, dir := range []string{os.TempDir(), "/tmp", "/var/tmp", "/dev/shm"} {
		if rel, err := filepath.Rel(dir, path); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			return true
		}
	}
	return false
}

func serviceUninstallCommand() *command {
	return &command{
		name:    "uninstall",
		summary: "Stop and remove everything service install set up",
		details: `Only files and crontab lines written by service install are removed. A run in
progress is left to finish. Configuration, state, archives and the binary
stay.`,
		setup: func(app *App, fs *flagSet, _ *globalOptions) func([]string) error {
			managerName := "auto"
			fs.stringVar(&managerName, "", "init", "<name>", "auto", "Service manager: auto, systemd or openwrt")
			return func([]string) error { return app.runServiceUninstall(managerName) }
		},
	}
}

func (app *App) runServiceUninstall(managerName string) error {
	host := app.host()
	manager, err := service.New(managerName, host.sys)
	if err != nil {
		return err
	}
	if !host.isRoot() {
		return errors.New("service uninstall needs root; run it with sudo")
	}
	removed, err := manager.Uninstall()
	for _, path := range removed {
		fmt.Fprintf(app.stdout, "removed %s\n", path)
	}
	if err != nil {
		return err
	}
	if len(removed) == 0 {
		fmt.Fprintln(app.stdout, "Nothing to remove: no service installed by backupload service install.")
	}
	return nil
}

func serviceStatusCommand() *command {
	return &command{
		name:    "status",
		summary: "Show whether the scheduled runs and the web UI service are installed and running",
		details: `Exit code 1 when nothing is installed, or an installed service is disabled or
not running. For the result of the backups themselves, see: backupload status`,
		setup: func(app *App, fs *flagSet, _ *globalOptions) func([]string) error {
			managerName := "auto"
			fs.stringVar(&managerName, "", "init", "<name>", "auto", "Service manager: auto, systemd or openwrt")
			return func([]string) error { return app.runServiceStatus(managerName) }
		},
	}
}

func (app *App) runServiceStatus(managerName string) error {
	host := app.host()
	manager, err := service.New(managerName, host.sys)
	if err != nil {
		return err
	}
	components, err := manager.Status()
	if err != nil {
		return err
	}
	fmt.Fprintf(app.stdout, "Service manager: %s\n", manager.Name())
	healthy, installed := true, false
	for _, c := range components {
		fmt.Fprintf(app.stdout, "\n%s:\n", c.Name)
		switch {
		case !c.Installed:
			fmt.Fprintln(app.stdout, "  not installed")
			continue
		case !c.Managed:
			fmt.Fprintf(app.stdout, "  %s exists but was not written by service install; not managed\n", c.Path)
			continue
		}
		installed = true
		healthy = healthy && c.Enabled && c.Active
		fmt.Fprintf(app.stdout, "  file:     %s\n  state:    %s\n", c.Path, c.State)
		if c.Command != "" {
			fmt.Fprintf(app.stdout, "  command:  %s\n", c.Command)
		}
		if c.Schedule != "" {
			fmt.Fprintf(app.stdout, "  schedule: %s\n", c.Schedule)
		}
	}
	if !installed {
		fmt.Fprintln(app.stdout, "\nInstall with: sudo backupload -c <config> service install")
	}
	if !installed || !healthy {
		return &exitError{code: exitFailure}
	}
	return nil
}
