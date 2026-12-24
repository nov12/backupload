// Package service installs backupload as system services: a daily scheduled
// `backupload run`, a frequent `backupload run --mode sync` for sync tasks,
// and `backupload serve` (web UI) started at boot.
//
// Supported are systemd (servers, Raspberry Pi OS, OpenMediaVault, ...) and
// OpenWrt (cron for the schedule, procd for the web UI). For systems whose
// own interface owns these settings (Synology, QNAP, TrueNAS, Unraid,
// pfSense, ...), Files prints what to enter by hand.
//
// Every file written carries Marker, and only files with it are ever
// replaced or removed; configuration, state and the binary are never touched.
package service

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nov12/backupload/internal/config"
)

// Marker identifies the files and crontab lines written by Install.
const Marker = `Managed by "backupload service install"; "backupload service uninstall" removes it.`

// cronMarker ends every managed crontab line.
const cronMarker = "# backupload service"

// ErrNoManager reports a system with neither systemd nor OpenWrt.
var ErrNoManager = errors.New("no supported service manager found (systemd or OpenWrt)")

// System is the machine services are installed on. Tests use a temporary
// Root and a fake Run.
type System struct {
	// Root is prepended to every path ("" for the real file system).
	Root string
	// Run runs a command and returns its combined output.
	Run func(name string, args ...string) (string, error)
}

// Host is the real machine.
func Host() System {
	return System{Run: func(name string, args ...string) (string, error) {
		out, err := exec.Command(name, args...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}}
}

func (s System) path(p string) string { return filepath.Join(s.Root, p) }

func (s System) exists(p string) bool {
	_, err := os.Stat(s.path(p))
	return err == nil
}

// run runs a command and turns a failure into an error with its output.
func (s System) run(name string, args ...string) error {
	out, err := s.Run(name, args...)
	if err != nil {
		if out != "" {
			return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, out)
		}
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

// Spec is what Install sets up.
type Spec struct {
	Binary string // absolute path of the backupload binary
	Config string // absolute path of the config file
	// Times are the daily run times ("03:30"); none installs no schedule.
	Times []string
	// SyncEvery is how often sync tasks run besides that, from
	// ParseInterval; 0 installs no such schedule.
	SyncEvery time.Duration
	// WebUI installs `backupload serve` as a service started at boot.
	WebUI bool
	// User runs all of them as this user; "" is root.
	User string
	// TZ sets the time zone of all of them; "" keeps the system's.
	TZ string
}

var timePattern = regexp.MustCompile(`^([01]?\d|2[0-3]):([0-5]\d)$`)

// ParseTimes checks a comma-separated list of daily times (HH:MM) and
// returns them sorted, without duplicates, as HH:MM.
func ParseTimes(list string) ([]string, error) {
	seen := map[string]bool{}
	var times []string
	for _, item := range strings.Split(list, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		match := timePattern.FindStringSubmatch(item)
		if match == nil {
			return nil, fmt.Errorf("invalid time %q, expected HH:MM such as 03:30", item)
		}
		hour, _ := strconv.Atoi(match[1])
		normalized := fmt.Sprintf("%02d:%s", hour, match[2])
		if !seen[normalized] {
			seen[normalized] = true
			times = append(times, normalized)
		}
	}
	if len(times) == 0 {
		return nil, errors.New("no time given, expected HH:MM such as 03:30")
	}
	sort.Strings(times)
	return times, nil
}

// ParseInterval checks how often sync tasks run: whole minutes that divide an
// hour or whole hours that divide a day, because cron can only express those,
// or 0 for never.
func ParseInterval(text string) (time.Duration, error) {
	const day = 24 * time.Hour
	d, err := config.ParseDuration(text)
	if err != nil {
		return 0, err
	}
	if d == 0 || (d >= time.Minute && d < time.Hour && d%time.Minute == 0 && time.Hour%d == 0) ||
		(d >= time.Hour && d <= day && d%time.Hour == 0 && day%d == 0) {
		return d, nil
	}
	return 0, fmt.Errorf("%q is not possible: use minutes that divide an hour or hours that divide a day, such as 1m, 5m, 15m, 1h or 6h, or 0", text)
}

// FormatInterval renders an interval from ParseInterval: "5m", "2h".
func FormatInterval(d time.Duration) string {
	if d >= time.Hour {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dm", int(d.Minutes()))
}

// File is a file Install writes. For a crontab, Content holds the managed
// lines only; the rest of the crontab is kept.
type File struct {
	Path    string
	Mode    os.FileMode
	Content string
	Crontab bool
}

// Plan is what Install does: write Files, then run Commands.
type Plan struct {
	Files    []File
	Commands [][]string
}

// Component names.
const (
	ComponentRun   = "scheduled run"
	ComponentWebUI = "web UI"
	ComponentSync  = "scheduled sync"
)

// Component is the state of one installed service.
type Component struct {
	Name string // ComponentRun, ComponentWebUI or ComponentSync
	Path string // the unit, init script or crontab
	// Installed: the file exists. Managed: it carries Marker; files without
	// it were written by hand and are left alone.
	Installed bool
	Managed   bool
	Enabled   bool
	Active    bool
	// State is what the service manager reports, e.g. "enabled, active".
	State string
	// Command is the command line the service runs; Schedule when it runs.
	Command  string
	Schedule string
}

// Manager installs and inspects services on one kind of system.
type Manager interface {
	Name() string
	// Defaults fills in what the system knows better, e.g. the time zone.
	Defaults(spec Spec) Spec
	// Plan returns the files and commands that install spec.
	Plan(spec Spec) Plan
	// Install carries out Plan(spec) and removes managed components that
	// spec leaves out, so a reinstall always matches what was asked for.
	// Files without Marker are only replaced with force. It returns what
	// it removed.
	Install(spec Spec, force bool) (removed []string, err error)
	// Uninstall stops and removes every managed service.
	Uninstall() ([]string, error)
	Status() ([]Component, error)
}

// RestartWebUICommand is the command that restarts the web UI service
// installed by m, e.g. after an upgrade.
func RestartWebUICommand(m Manager) string {
	if m.Name() == "openwrt" {
		return openWrtInitScript + " restart"
	}
	return "systemctl restart " + systemdWebUIUnit
}

// Names lists the managers New accepts.
var Names = []string{"systemd", "openwrt", "cron"}

// New returns the manager called name, or detects one for "auto" / "".
func New(name string, sys System) (Manager, error) {
	switch name {
	case "", "auto":
		switch {
		case sys.exists("/etc/openwrt_release"):
			return &openWrt{sys: sys}, nil
		case sys.exists("/run/systemd/system"):
			return &systemd{sys: sys}, nil
		}
		return nil, ErrNoManager
	case "systemd":
		return &systemd{sys: sys}, nil
	case "openwrt":
		return &openWrt{sys: sys}, nil
	case "cron":
		return cronOnly{}, nil
	}
	return nil, fmt.Errorf("unknown service manager %q (one of: auto, %s)", name, strings.Join(Names, ", "))
}

// writeManaged writes f unless a file without Marker is in the way.
func (s System) writeManaged(f File, force bool) error {
	path := s.path(f.Path)
	if old, err := os.ReadFile(path); err == nil && !strings.Contains(string(old), Marker) && !force {
		return fmt.Errorf("%s exists and was not written by backupload service install; remove it or use --force to replace it", f.Path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".backupload-tmp"
	if err := os.WriteFile(tmp, []byte(f.Content), f.Mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, f.Mode); err != nil { // WriteFile's mode is filtered by the umask
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// managed reports whether the file at p exists and carries Marker.
func (s System) managed(p string) (installed, managed bool, content string) {
	data, err := os.ReadFile(s.path(p))
	if err != nil {
		return false, false, ""
	}
	return true, strings.Contains(string(data), Marker), string(data)
}

// removeManaged deletes p if it carries Marker.
func (s System) removeManaged(p string) (bool, error) {
	installed, managed, _ := s.managed(p)
	if !installed || !managed {
		return false, nil
	}
	return true, os.Remove(s.path(p))
}

var userPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

// ValidUser reports whether name can be written into unit files and init
// scripts as a user name.
func ValidUser(name string) bool { return userPattern.MatchString(name) }

// ValidPath reports whether p can be written into unit files, init scripts
// and crontabs: absolute, without line breaks.
func ValidPath(p string) bool {
	return filepath.IsAbs(p) && !strings.ContainsAny(p, "\r\n\x00")
}

// CheckSpec reports what in spec cannot be written safely for manager m.
func CheckSpec(m Manager, spec Spec) error {
	if spec.User != "" && !ValidUser(spec.User) {
		return fmt.Errorf("%q is not a user name", spec.User)
	}
	for _, p := range []string{spec.Binary, spec.Config} {
		if !ValidPath(p) {
			return fmt.Errorf("%q: the path must be absolute and must not contain line breaks", p)
		}
		// cron turns % into a line break, and BusyBox and Vixie cron
		// differ in how it can be escaped.
		if m.Name() != "systemd" && strings.Contains(p, "%") {
			return fmt.Errorf("%q: cron cannot run paths containing %%; move the file", p)
		}
	}
	if spec.TZ != "" && !ValidZone(spec.TZ) {
		return fmt.Errorf("%q is not a time zone name such as Asia/Shanghai or Europe/Berlin", spec.TZ)
	}
	return nil
}

// ValidZone reports whether name is a time zone this binary knows.
func ValidZone(name string) bool {
	if name == "" || strings.ContainsAny(name, " \t\n'\"") {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// ShellQuote quotes s for /bin/sh.
func ShellQuote(s string) string { return shellQuote(s) }

func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func shellCommand(args ...string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = shellQuote(arg)
	}
	return strings.Join(quoted, " ")
}

func runArgs(spec Spec) []string   { return []string{spec.Binary, "-c", spec.Config, "run"} }
func serveArgs(spec Spec) []string { return []string{spec.Binary, "-c", spec.Config, "serve"} }

// syncArgs selects the sync tasks by mode, not by name, so that tasks added
// to the config later are synced too.
func syncArgs(spec Spec) []string { return append(runArgs(spec), "--mode", "sync") }

// scheduled reports whether spec runs anything on a schedule.
func (spec Spec) scheduled() bool { return len(spec.Times) > 0 || spec.SyncEvery > 0 }

// cronLines are crontab lines running spec at its times, each ending in
// cronMarker. Output goes to syslog: cron would discard it.
func cronLines(spec Spec) []string {
	line := func(when string, args []string) string {
		command := shellCommand(args...)
		if spec.TZ != "" {
			command = "TZ=" + shellQuote(spec.TZ) + " " + command
		}
		return fmt.Sprintf("%s %s 2>&1 | logger -t backupload %s", when, command, cronMarker)
	}
	var lines []string
	for _, t := range spec.Times {
		hour, minute := clock(t)
		lines = append(lines, line(fmt.Sprintf("%d %d * * *", minute, hour), runArgs(spec)))
	}
	if spec.SyncEvery > 0 {
		lines = append(lines, line(cronInterval(spec.SyncEvery), syncArgs(spec)))
	}
	return lines
}

// cronInterval is the cron schedule for an interval from ParseInterval.
func cronInterval(d time.Duration) string {
	switch minutes, hours := int(d.Minutes()), int(d.Hours()); {
	case minutes == 1:
		return "* * * * *"
	case minutes < 60:
		return fmt.Sprintf("*/%d * * * *", minutes)
	case hours == 1:
		return "0 * * * *"
	case hours < 24:
		return fmt.Sprintf("0 */%d * * *", hours)
	default:
		return "0 0 * * *"
	}
}

// clock splits a time from ParseTimes into hour and minute.
func clock(t string) (hour, minute int) {
	h, m, _ := strings.Cut(t, ":")
	hour, _ = strconv.Atoi(h)
	minute, _ = strconv.Atoi(m)
	return hour, minute
}

// cronOnly prints crontab lines for systems whose task scheduler is set up
// by hand; it installs nothing.
type cronOnly struct{}

func (cronOnly) Name() string { return "cron" }

func (cronOnly) Defaults(spec Spec) Spec { return spec }

func (cronOnly) Plan(spec Spec) Plan {
	var plan Plan
	if spec.scheduled() {
		plan.Files = append(plan.Files, File{Path: "crontab (crontab -e, or the system's task scheduler)", Crontab: true, Content: strings.Join(cronLines(spec), "\n") + "\n"})
	}
	if spec.WebUI {
		command := shellCommand(serveArgs(spec)...)
		if spec.TZ != "" {
			command = "TZ=" + shellQuote(spec.TZ) + " " + command
		}
		plan.Files = append(plan.Files, File{Path: "command to start at boot (e.g. a boot-up task)", Content: command + " >> /var/log/backupload-serve.log 2>&1 &\n"})
	}
	return plan
}

func (cronOnly) Install(Spec, bool) ([]string, error) {
	return nil, errors.New("cron: nothing is installed automatically; use --print and add the lines with crontab -e or the system's task scheduler")
}

func (cronOnly) Uninstall() ([]string, error) {
	return nil, errors.New("cron: remove the backupload lines with crontab -e or the system's task scheduler")
}

func (cronOnly) Status() ([]Component, error) {
	return nil, errors.New("cron: check the system's task scheduler")
}
