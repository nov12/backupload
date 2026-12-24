package service

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

const (
	openWrtInitScript = "/etc/init.d/backupload"
	openWrtCron       = "/etc/init.d/cron"
)

// openWrt schedules runs with cron (/etc/crontabs) and starts the web UI
// with procd. OpenWrt's TZ setting ("CST-8") is not a zone name Go
// understands, so Defaults takes the zone name from the system settings.
type openWrt struct {
	sys System
}

func (*openWrt) Name() string { return "openwrt" }

func crontabPath(user string) string {
	if user == "" {
		user = "root"
	}
	return "/etc/crontabs/" + user
}

// Defaults fills in the time zone configured under System → System.
func (m *openWrt) Defaults(spec Spec) Spec {
	if spec.TZ == "" {
		// LuCI stores names with spaces ("America/Argentina/Buenos Aires").
		zone, err := m.sys.Run("uci", "-q", "get", "system.@system[0].zonename")
		if zone = strings.ReplaceAll(strings.TrimSpace(zone), " ", "_"); err == nil && ValidZone(zone) {
			spec.TZ = zone
		}
	}
	return spec
}

func (m *openWrt) Plan(spec Spec) Plan {
	var plan Plan
	if spec.scheduled() {
		plan.Files = append(plan.Files, File{Path: crontabPath(spec.User), Mode: 0o600, Crontab: true, Content: strings.Join(cronLines(spec), "\n") + "\n"})
		plan.Commands = append(plan.Commands, []string{openWrtCron, "enable"}, []string{openWrtCron, "restart"})
	}
	if spec.WebUI {
		var params strings.Builder
		if spec.TZ != "" {
			fmt.Fprintf(&params, "\tprocd_set_param env TZ=%s\n", shellQuote(spec.TZ))
		}
		if spec.User != "" {
			fmt.Fprintf(&params, "\tprocd_set_param user %s\n", shellQuote(spec.User))
		}
		plan.Files = append(plan.Files, File{Path: openWrtInitScript, Mode: 0o755, Content: `#!/bin/sh /etc/rc.common
# ` + Marker + `
START=99
STOP=10
USE_PROCD=1

start_service() {
	procd_open_instance
	procd_set_param command ` + shellCommand(serveArgs(spec)...) + "\n" + params.String() + `	procd_set_param respawn
	procd_set_param stdout 1
	procd_set_param stderr 1
	procd_close_instance
}
`})
		plan.Commands = append(plan.Commands, []string{openWrtInitScript, "enable"}, []string{openWrtInitScript, "restart"})
	}
	return plan
}

func (m *openWrt) Install(spec Spec, force bool) ([]string, error) {
	plan := m.Plan(spec)
	if err := m.sys.writeFiles(plan, force); err != nil {
		return nil, err
	}
	// Managed lines in other crontabs (e.g. after --user changed) and
	// components spec leaves out are removed.
	keep := ""
	if spec.scheduled() {
		keep = crontabPath(spec.User)
	}
	removed, cronChanged, err := m.removeCronLines(keep)
	if err != nil {
		return removed, err
	}
	if cronChanged && !spec.scheduled() { // otherwise the plan restarts cron
		if err := m.sys.run(openWrtCron, "restart"); err != nil {
			return removed, err
		}
	}
	if !spec.WebUI {
		script, err := m.removeInitScript()
		removed = append(removed, script...)
		if err != nil {
			return removed, err
		}
	}
	return removed, m.sys.runCommands(plan.Commands)
}

// updateCrontab replaces the managed lines of a crontab with lines and
// keeps every other line, and the file's mode. lines "" only removes them.
func (s System) updateCrontab(path, lines string) error {
	mode := os.FileMode(0o600)
	data, err := os.ReadFile(s.path(path))
	switch {
	case err == nil:
		if info, err := os.Stat(s.path(path)); err == nil {
			mode = info.Mode().Perm()
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	content := unmanagedLines(string(data))
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	content += lines
	return s.writeManaged(File{Path: path, Mode: mode, Content: content}, true)
}

// unmanagedLines is crontab without the managed lines; everything else,
// blank lines and comments included, stays as it is.
func unmanagedLines(crontab string) string {
	var kept []string
	for _, line := range strings.SplitAfter(crontab, "\n") {
		if !strings.HasSuffix(strings.TrimRight(line, "\r\n"), cronMarker) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "")
}

func managedLines(crontab string) []string {
	var lines []string
	for _, line := range strings.Split(crontab, "\n") {
		if strings.HasSuffix(line, cronMarker) {
			lines = append(lines, line)
		}
	}
	return lines
}

// crontabs lists the crontab files under /etc/crontabs.
func (m *openWrt) crontabs() []string {
	entries, _ := os.ReadDir(m.sys.path("/etc/crontabs"))
	var paths []string
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			paths = append(paths, "/etc/crontabs/"+entry.Name())
		}
	}
	return paths
}

func (m *openWrt) Uninstall() ([]string, error) {
	removed, cronChanged, err := m.removeCronLines("")
	errs := []error{err}
	if cronChanged {
		errs = append(errs, m.sys.run(openWrtCron, "restart"))
	}
	script, err := m.removeInitScript()
	return append(removed, script...), errors.Join(append(errs, err)...)
}

// removeCronLines removes the managed lines from every crontab except keep.
func (m *openWrt) removeCronLines(keep string) (removed []string, changed bool, err error) {
	var errs []error
	for _, path := range m.crontabs() {
		data, _ := os.ReadFile(m.sys.path(path))
		if path == keep || len(managedLines(string(data))) == 0 {
			continue
		}
		if err := m.sys.updateCrontab(path, ""); err != nil {
			errs = append(errs, err)
			continue
		}
		changed = true
		removed = append(removed, path+" (backupload lines)")
	}
	return removed, changed, errors.Join(errs...)
}

// removeInitScript stops, disables and deletes the managed init script.
func (m *openWrt) removeInitScript() ([]string, error) {
	if _, managed, _ := m.sys.managed(openWrtInitScript); !managed {
		return nil, nil
	}
	var errs []error
	for _, action := range []string{"stop", "disable"} {
		errs = append(errs, m.sys.run(openWrtInitScript, action))
	}
	ok, err := m.sys.removeManaged(openWrtInitScript)
	errs = append(errs, err)
	if ok {
		return []string{openWrtInitScript}, errors.Join(errs...)
	}
	return nil, errors.Join(errs...)
}

func (m *openWrt) Status() ([]Component, error) {
	run := Component{Name: ComponentRun, Path: crontabPath("")}
	sync := Component{Name: ComponentSync, Path: crontabPath("")}
	for _, path := range m.crontabs() {
		data, _ := os.ReadFile(m.sys.path(path))
		lines := managedLines(string(data))
		if len(lines) == 0 {
			continue
		}
		_, enabledErr := m.sys.Run(openWrtCron, "enabled")
		_, runningErr := m.sys.Run("pidof", "crond")
		installed := func(c *Component, command string) {
			c.Path, c.Installed, c.Managed, c.Command = path, true, true, command
			c.Enabled, c.Active = enabledErr == nil, runningErr == nil
			c.State = describe(c.Enabled, c.Active, "cron")
		}
		var times []string
		for _, line := range lines {
			fields := strings.Fields(line)
			if len(fields) <= 5 {
				continue
			}
			command := strings.TrimSpace(strings.TrimSuffix(strings.Join(fields[5:], " "), cronMarker))
			if strings.Contains(command, " run --mode sync ") {
				installed(&sync, command)
				sync.Schedule = "cron " + strings.Join(fields[:5], " ")
				continue
			}
			installed(&run, command)
			hour, minute := clock(fields[1] + ":" + fields[0])
			times = append(times, fmt.Sprintf("%02d:%02d", hour, minute))
			run.Schedule = "daily at " + strings.Join(times, ", ")
		}
	}

	web := Component{Name: ComponentWebUI, Path: openWrtInitScript}
	var script string
	web.Installed, web.Managed, script = m.sys.managed(openWrtInitScript)
	if web.Installed {
		if line := unitValue(strings.ReplaceAll(script, "\tprocd_set_param command ", "command="), "command"); line != "" {
			web.Command = line
		}
		_, enabledErr := m.sys.Run(openWrtInitScript, "enabled")
		_, runningErr := m.sys.Run(openWrtInitScript, "running")
		web.Enabled, web.Active = enabledErr == nil, runningErr == nil
		web.State = describe(web.Enabled, web.Active, "")
	}
	return []Component{run, web, sync}, nil
}

func describe(enabled, active bool, what string) string {
	state := "disabled"
	if enabled {
		state = "enabled"
	}
	if active {
		state += ", running"
	} else {
		state += ", not running"
	}
	if what != "" {
		state = what + " " + state
	}
	return state
}
