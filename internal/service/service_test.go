package service

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSystem is a System in a temporary root that records commands.
type fakeSystem struct {
	System
	mu       sync.Mutex
	commands []string
	outputs  map[string]string // command line -> output
	failing  map[string]bool   // command lines that fail
}

func newFakeSystem(t *testing.T) *fakeSystem {
	f := &fakeSystem{outputs: map[string]string{}, failing: map[string]bool{}}
	f.System = System{Root: t.TempDir(), Run: func(name string, args ...string) (string, error) {
		line := strings.Join(append([]string{name}, args...), " ")
		f.mu.Lock()
		defer f.mu.Unlock()
		f.commands = append(f.commands, line)
		if f.failing[line] {
			return f.outputs[line], errors.New("exit status 1")
		}
		return f.outputs[line], nil
	}}
	return f
}

func (f *fakeSystem) takeCommands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	commands := f.commands
	f.commands = nil
	return commands
}

func (f *fakeSystem) read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(f.path(path))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (f *fakeSystem) write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.path(path)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.path(path), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

var testSpec = Spec{Binary: "/usr/local/bin/backupload", Config: "/etc/backupload/config.toml", Times: []string{"03:30"}, WebUI: true}

func TestParseTimes(t *testing.T) {
	t.Parallel()
	got, err := ParseTimes(" 23:59,3:30,03:30,00:05")
	if err != nil || !reflect.DeepEqual(got, []string{"00:05", "03:30", "23:59"}) {
		t.Fatalf("ParseTimes = %v, %v", got, err)
	}
	for _, bad := range []string{"", "24:00", "3", "12:60", "noon", "3:30;rm"} {
		if _, err := ParseTimes(bad); err == nil {
			t.Errorf("ParseTimes(%q) must fail", bad)
		}
	}
}

func TestDetect(t *testing.T) {
	t.Parallel()
	sys := newFakeSystem(t)
	if _, err := New("auto", sys.System); !errors.Is(err, ErrNoManager) {
		t.Fatalf("empty system: %v", err)
	}
	if err := os.MkdirAll(sys.path("/run/systemd/system"), 0o755); err != nil {
		t.Fatal(err)
	}
	if m, err := New("", sys.System); err != nil || m.Name() != "systemd" {
		t.Fatalf("systemd: %v %v", m, err)
	}
	sys.write(t, "/etc/openwrt_release", "DISTRIB_ID='OpenWrt'\n")
	if m, err := New("auto", sys.System); err != nil || m.Name() != "openwrt" {
		t.Fatalf("openwrt: %v %v", m, err)
	}
	if _, err := New("launchd", sys.System); err == nil {
		t.Fatal("unknown manager must fail")
	}
}

func TestSystemdQuote(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"/usr/bin/backupload":  "/usr/bin/backupload",
		"/opt/my backups/x":    `"/opt/my backups/x"`,
		"/data/100%/config":    `"/data/100%%/config"`,
		`/a"b\c`:               `"/a\"b\\c"`,
		"/home/$USER/c.toml":   `"/home/$$USER/c.toml"`,
		"TZ=America/Sao_Paulo": "TZ=America/Sao_Paulo",
	}
	for in, want := range cases {
		if got := systemdQuote(in); got != want {
			t.Errorf("systemdQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestSystemdInstallUninstall(t *testing.T) {
	t.Parallel()
	sys := newFakeSystem(t)
	m, _ := New("systemd", sys.System)
	spec := testSpec
	spec.Config = "/srv/my backups/config.toml"
	spec.Times = []string{"03:30", "15:00"}
	spec.User = "backup"
	if _, err := m.Install(spec, false); err != nil {
		t.Fatal(err)
	}

	service := sys.read(t, "/etc/systemd/system/backupload.service")
	timer := sys.read(t, "/etc/systemd/system/backupload.timer")
	web := sys.read(t, "/etc/systemd/system/backupload-webui.service")
	for _, want := range []string{Marker, "Type=oneshot", `ExecStart=/usr/local/bin/backupload -c "/srv/my backups/config.toml" run`, "User=backup", "After=network-online.target"} {
		if !strings.Contains(service, want) {
			t.Errorf("run unit lacks %q:\n%s", want, service)
		}
	}
	for _, want := range []string{"OnCalendar=*-*-* 03:30:00\n", "OnCalendar=*-*-* 15:00:00\n", "Persistent=true", "WantedBy=timers.target"} {
		if !strings.Contains(timer, want) {
			t.Errorf("timer lacks %q:\n%s", want, timer)
		}
	}
	for _, want := range []string{`ExecStart=/usr/local/bin/backupload -c "/srv/my backups/config.toml" serve`, "Restart=on-failure", "WantedBy=multi-user.target"} {
		if !strings.Contains(web, want) {
			t.Errorf("web UI unit lacks %q:\n%s", want, web)
		}
	}
	// In-place upgrades rename a new binary next to the old one, which
	// read-only sandboxing would block.
	for _, forbidden := range []string{"ProtectSystem", "ReadOnlyPaths", "ProtectHome"} {
		if strings.Contains(web, forbidden) {
			t.Errorf("web UI unit must not use %s: it breaks in-place upgrades", forbidden)
		}
	}
	wantCommands := []string{"systemctl daemon-reload",
		"systemctl enable backupload.timer", "systemctl restart backupload.timer",
		"systemctl enable backupload-webui.service", "systemctl restart backupload-webui.service"}
	if got := sys.takeCommands(); !reflect.DeepEqual(got, wantCommands) {
		t.Fatalf("commands = %q", got)
	}

	sys.outputs["systemctl is-enabled backupload.timer"] = "enabled"
	sys.outputs["systemctl is-active backupload.timer"] = "active"
	sys.outputs["systemctl show --property=NextElapseUSecRealtime --value backupload.timer"] = "Thu 2026-12-18 03:30:00 UTC"
	sys.outputs["systemctl is-enabled backupload-webui.service"] = "enabled"
	sys.outputs["systemctl is-active backupload-webui.service"] = "failed"
	status, err := m.Status()
	if err != nil {
		t.Fatal(err)
	}
	if run := status[0]; !run.Managed || !run.Enabled || !run.Active || !strings.Contains(run.Schedule, "next run Thu 2026-12-18") ||
		!strings.Contains(run.Command, "run") {
		t.Fatalf("run status: %+v", run)
	}
	if web := status[1]; !web.Managed || !web.Enabled || web.Active || web.State != "enabled, failed" {
		t.Fatalf("web status: %+v", web)
	}

	// A hand-written unit is never removed.
	removed, err := m.Uninstall()
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 3 {
		t.Fatalf("removed %v", removed)
	}
	for _, unit := range []string{"backupload.service", "backupload.timer", "backupload-webui.service"} {
		if sys.exists("/etc/systemd/system/" + unit) {
			t.Errorf("%s still there", unit)
		}
	}
	commands := sys.takeCommands()
	if !reflect.DeepEqual(commands[len(commands)-3:], []string{"systemctl disable --now backupload.timer", "systemctl disable --now backupload-webui.service", "systemctl daemon-reload"}) {
		t.Fatalf("uninstall commands = %q", commands)
	}
}

func TestSystemdLeavesHandWrittenUnitsAlone(t *testing.T) {
	t.Parallel()
	sys := newFakeSystem(t)
	m, _ := New("systemd", sys.System)
	handWritten := "[Service]\nExecStart=/usr/local/bin/backupload run\n"
	sys.write(t, "/etc/systemd/system/backupload.service", handWritten)

	_, err := m.Install(testSpec, false)
	if err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected a refusal naming --force, got %v", err)
	}
	if sys.exists("/etc/systemd/system/backupload.timer") || len(sys.takeCommands()) != 0 {
		t.Fatal("nothing may be written or run when a file is in the way")
	}
	if removed, err := m.Uninstall(); err != nil || len(removed) != 0 || sys.read(t, "/etc/systemd/system/backupload.service") != handWritten {
		t.Fatalf("uninstall must keep hand-written units: %v %v", removed, err)
	}
	if _, err := m.Install(testSpec, true); err != nil || !strings.Contains(sys.read(t, "/etc/systemd/system/backupload.service"), Marker) {
		t.Fatalf("--force replaces it: %v", err)
	}
}

func TestOpenWrtInstallUninstall(t *testing.T) {
	t.Parallel()
	sys := newFakeSystem(t)
	sys.outputs["uci -q get system.@system[0].zonename"] = "Asia/Shanghai"
	other := "# my jobs\n\n0 4 * * * /usr/bin/other-job\n"
	sys.write(t, "/etc/crontabs/root", other)
	if err := os.Chmod(sys.path("/etc/crontabs/root"), 0o640); err != nil {
		t.Fatal(err)
	}

	m, _ := New("openwrt", sys.System)
	spec := m.Defaults(testSpec)
	if spec.TZ != "Asia/Shanghai" {
		t.Fatalf("time zone from uci: %q", spec.TZ)
	}
	if _, err := m.Install(spec, false); err != nil {
		t.Fatal(err)
	}
	crontab := sys.read(t, "/etc/crontabs/root")
	wantLine := "30 3 * * * TZ=Asia/Shanghai /usr/local/bin/backupload -c /etc/backupload/config.toml run 2>&1 | logger -t backupload # backupload service\n"
	if crontab != other+wantLine {
		t.Fatalf("crontab (other lines, blank ones included, must stay):\n%s", crontab)
	}
	if info, _ := os.Stat(sys.path("/etc/crontabs/root")); info.Mode().Perm() != 0o640 {
		t.Fatalf("the crontab's mode must be kept, got %v", info.Mode().Perm())
	}
	script := sys.read(t, "/etc/init.d/backupload")
	for _, want := range []string{"#!/bin/sh /etc/rc.common\n", Marker, "USE_PROCD=1",
		"procd_set_param command /usr/local/bin/backupload -c /etc/backupload/config.toml serve", "procd_set_param env TZ=Asia/Shanghai", "procd_set_param respawn"} {
		if !strings.Contains(script, want) {
			t.Errorf("init script lacks %q:\n%s", want, script)
		}
	}
	if info, err := os.Stat(sys.path("/etc/init.d/backupload")); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("init script must be executable: %v %v", info.Mode(), err)
	}
	if sh, err := exec.LookPath("sh"); err == nil {
		if out, err := exec.Command(sh, "-n", sys.path("/etc/init.d/backupload")).CombinedOutput(); err != nil {
			t.Fatalf("init script is not valid shell: %v %s", err, out)
		}
	}
	commands := sys.takeCommands()
	if !reflect.DeepEqual(commands[1:], []string{"/etc/init.d/cron enable", "/etc/init.d/cron restart", "/etc/init.d/backupload enable", "/etc/init.d/backupload restart"}) {
		t.Fatalf("commands = %q", commands)
	}

	// Reinstalling with other times replaces the managed lines only.
	spec.Times = []string{"00:05"}
	if _, err := m.Install(spec, false); err != nil {
		t.Fatal(err)
	}
	crontab = sys.read(t, "/etc/crontabs/root")
	if !strings.HasPrefix(crontab, other) || strings.Count(crontab, cronMarker) != 1 || !strings.Contains(crontab, "\n5 0 * * * TZ=") {
		t.Fatalf("crontab after reinstall:\n%s", crontab)
	}

	sys.failing["/etc/init.d/backupload running"] = true
	status, err := m.Status()
	if err != nil {
		t.Fatal(err)
	}
	if run := status[0]; !run.Managed || run.Schedule != "daily at 00:05" || !strings.HasPrefix(run.Command, "TZ=Asia/Shanghai /usr/local/bin/backupload") {
		t.Fatalf("run status: %+v", run)
	}
	if web := status[1]; !web.Managed || !web.Enabled || web.Active || !strings.Contains(web.Command, "serve") {
		t.Fatalf("web status: %+v", web)
	}

	removed, err := m.Uninstall()
	if err != nil || len(removed) != 2 {
		t.Fatalf("uninstall: %v %v", removed, err)
	}
	if got := sys.read(t, "/etc/crontabs/root"); got != other {
		t.Fatalf("other crontab lines must stay:\n%s", got)
	}
	if sys.exists("/etc/init.d/backupload") {
		t.Fatal("init script still there")
	}
}

func TestOpenWrtIgnoresUnknownZone(t *testing.T) {
	t.Parallel()
	sys := newFakeSystem(t)
	sys.outputs["uci -q get system.@system[0].zonename"] = "CST-8"
	m, _ := New("openwrt", sys.System)
	if spec := m.Defaults(testSpec); spec.TZ != "" {
		t.Fatalf("POSIX TZ strings are not zone names: %q", spec.TZ)
	}
}

func TestCronOnlyPrintsButNeverInstalls(t *testing.T) {
	t.Parallel()
	m, _ := New("cron", System{})
	plan := m.Plan(testSpec)
	if len(plan.Files) != 2 || !strings.Contains(plan.Files[0].Content, "30 3 * * * /usr/local/bin/backupload") ||
		!strings.Contains(plan.Files[1].Content, "serve") {
		t.Fatalf("plan: %+v", plan)
	}
	if _, err := m.Install(testSpec, false); err == nil {
		t.Fatal("cron must not install anything")
	}
}

func TestValidUserAndPath(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{"backup": true, "_svc": true, "a.b-c": true, "": false, "root\nUser=x": false, "-x": false, "a b": false} {
		if got := ValidUser(name); got != want {
			t.Errorf("ValidUser(%q) = %v", name, got)
		}
	}
	for p, want := range map[string]bool{"/usr/bin/backupload": true, "/my dir/x": true, "relative/x": false, "/a\nExecStart=/bin/sh": false} {
		if got := ValidPath(p); got != want {
			t.Errorf("ValidPath(%q) = %v", p, got)
		}
	}
}

func TestShellQuote(t *testing.T) {
	t.Parallel()
	cases := map[string]string{"/usr/bin/backupload": "/usr/bin/backupload", "/my dir/x": "'/my dir/x'", "it's": `'it'\''s'`, "": "''"}
	for in, want := range cases {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

// Reinstalling with fewer components removes the ones left out, so the
// system always matches the last install.
func TestSystemdReinstallRemovesComponentsLeftOut(t *testing.T) {
	t.Parallel()
	sys := newFakeSystem(t)
	m, _ := New("systemd", sys.System)
	if _, err := m.Install(testSpec, false); err != nil {
		t.Fatal(err)
	}
	sys.takeCommands()

	runOnly := testSpec
	runOnly.WebUI = false
	removed, err := m.Install(runOnly, false)
	if err != nil || !reflect.DeepEqual(removed, []string{"/etc/systemd/system/backupload-webui.service"}) {
		t.Fatalf("removed %v, %v", removed, err)
	}
	if sys.exists("/etc/systemd/system/backupload-webui.service") || !sys.exists("/etc/systemd/system/backupload.timer") {
		t.Fatal("only the web UI unit may go")
	}
	commands := sys.takeCommands()
	if commands[0] != "systemctl disable --now backupload-webui.service" || commands[1] != "systemctl daemon-reload" {
		t.Fatalf("the left-out unit must be disabled before the reload: %q", commands)
	}

	webOnly := testSpec
	webOnly.Times = nil
	if removed, err := m.Install(webOnly, false); err != nil || len(removed) != 2 {
		t.Fatalf("removed %v, %v", removed, err)
	}
	if sys.exists("/etc/systemd/system/backupload.timer") || sys.exists("/etc/systemd/system/backupload.service") ||
		!sys.exists("/etc/systemd/system/backupload-webui.service") {
		t.Fatal("only the scheduled run may go")
	}
}

func TestOpenWrtReinstallMovesAndRemovesComponents(t *testing.T) {
	t.Parallel()
	sys := newFakeSystem(t)
	m, _ := New("openwrt", sys.System)
	if _, err := m.Install(testSpec, false); err != nil {
		t.Fatal(err)
	}
	asBackup := testSpec
	asBackup.User = "backup"
	asBackup.WebUI = false
	removed, err := m.Install(asBackup, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(removed, []string{"/etc/crontabs/root (backupload lines)", "/etc/init.d/backupload"}) {
		t.Fatalf("removed %v", removed)
	}
	if strings.Contains(sys.read(t, "/etc/crontabs/root"), cronMarker) || !strings.Contains(sys.read(t, "/etc/crontabs/backup"), cronMarker) {
		t.Fatal("a changed --user must move the schedule, not add a second one")
	}
	if sys.exists("/etc/init.d/backupload") {
		t.Fatal("the web UI script must go when it is left out")
	}
}

func TestCheckSpec(t *testing.T) {
	t.Parallel()
	systemdManager, _ := New("systemd", System{})
	openWrtManager, _ := New("openwrt", System{})
	cronManager, _ := New("cron", System{})
	percent := testSpec
	percent.Config = "/data/100%/config.toml"
	if err := CheckSpec(systemdManager, percent); err != nil {
		t.Fatalf("systemd escapes %%: %v", err)
	}
	for _, m := range []Manager{openWrtManager, cronManager} {
		if err := CheckSpec(m, percent); err == nil {
			t.Errorf("%s: cron cannot run a path with %%", m.Name())
		}
	}
	for _, bad := range []Spec{
		{Binary: "relative/backupload", Config: "/c.toml"},
		{Binary: "/b", Config: "/c.toml", User: "root\nUser=x"},
		{Binary: "/b", Config: "/c.toml", TZ: "CST-8"},
	} {
		if err := CheckSpec(systemdManager, bad); err == nil {
			t.Errorf("CheckSpec(%+v) must fail", bad)
		}
	}
}

func TestOpenWrtZoneWithSpaces(t *testing.T) {
	t.Parallel()
	sys := newFakeSystem(t)
	sys.outputs["uci -q get system.@system[0].zonename"] = "America/Argentina/Buenos Aires"
	m, _ := New("openwrt", sys.System)
	if spec := m.Defaults(testSpec); spec.TZ != "America/Argentina/Buenos_Aires" {
		t.Fatalf("LuCI zone names with spaces: %q", spec.TZ)
	}
}

func TestParseInterval(t *testing.T) {
	t.Parallel()
	for text, cron := range map[string]string{"1m": "* * * * *", "5m": "*/5 * * * *", "60s": "* * * * *", "30m": "*/30 * * * *", "1h": "0 * * * *", "60m": "0 * * * *", "6h": "0 */6 * * *", "24h": "0 0 * * *", "1d": "0 0 * * *"} {
		d, err := ParseInterval(text)
		if err != nil || cronInterval(d) != cron {
			t.Errorf("%s: %q, %v; want %q", text, cronInterval(d), err, cron)
		}
		if again, err := ParseInterval(FormatInterval(d)); err != nil || again != d {
			t.Errorf("%s is formatted as %s", text, FormatInterval(d))
		}
	}
	if d, err := ParseInterval("0"); d != 0 || err != nil {
		t.Errorf("0: %v, %v", d, err)
	}
	for _, bad := range []string{"30s", "7m", "90m", "5h", "2d", "-5m", "often"} {
		if _, err := ParseInterval(bad); err == nil {
			t.Errorf("ParseInterval(%q) must fail", bad)
		}
	}
}

func TestSyncSchedule(t *testing.T) {
	t.Parallel()
	spec := testSpec
	spec.SyncEvery = 5 * time.Minute

	sys := newFakeSystem(t)
	m, _ := New("systemd", sys.System)
	if _, err := m.Install(spec, false); err != nil {
		t.Fatal(err)
	}
	if unit := sys.read(t, "/etc/systemd/system/backupload-sync.service"); !strings.Contains(unit, "Type=oneshot\nExecStart=/usr/local/bin/backupload -c /etc/backupload/config.toml run --mode sync\n") {
		t.Fatalf("unit:\n%s", unit)
	}
	sys.outputs["systemctl is-enabled backupload-sync.timer"] = "enabled"
	sys.outputs["systemctl is-active backupload-sync.timer"] = "active"
	status, err := m.Status()
	if err != nil {
		t.Fatal(err)
	}
	if sync := status[2]; sync.Name != ComponentSync || !sync.Active || sync.Schedule != "5m after the last sync" || !strings.HasSuffix(sync.Command, "run --mode sync") {
		t.Fatalf("status: %+v", sync)
	}
	sys.takeCommands()
	if removed, err := m.Uninstall(); err != nil || len(removed) != 5 {
		t.Fatalf("removed %v, %v", removed, err)
	}
	for _, command := range sys.takeCommands() {
		if strings.HasSuffix(command, "backupload-sync.service") {
			t.Fatalf("a sync in progress is left to finish: %s", command)
		}
	}

	sys = newFakeSystem(t)
	m, _ = New("openwrt", sys.System)
	if _, err := m.Install(spec, false); err != nil {
		t.Fatal(err)
	}
	crontab := sys.read(t, "/etc/crontabs/root")
	if want := "*/5 * * * * /usr/local/bin/backupload -c /etc/backupload/config.toml run --mode sync 2>&1 | logger -t backupload # backupload service\n"; !strings.Contains(crontab, want) || strings.Count(crontab, "\n") != 2 {
		t.Fatalf("crontab:\n%s", crontab)
	}
	if status, err = m.Status(); err != nil {
		t.Fatal(err)
	}
	if run, sync := status[0], status[2]; run.Schedule != "daily at 03:30" || strings.Contains(run.Command, "--mode") || !sync.Managed || sync.Schedule != "cron */5 * * * *" {
		t.Fatalf("status: %+v %+v", run, sync)
	}
	// Only syncs scheduled: the crontab stays in use.
	spec.Times = nil
	if _, err := m.Install(spec, false); err != nil {
		t.Fatal(err)
	}
	if crontab := sys.read(t, "/etc/crontabs/root"); strings.Count(crontab, "\n") != 1 || !strings.Contains(crontab, "--mode sync") {
		t.Fatalf("crontab:\n%s", crontab)
	}
}
