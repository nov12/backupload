package service

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	systemdDir        = "/etc/systemd/system"
	systemdRunUnit    = "backupload.service"
	systemdTimerUnit  = "backupload.timer"
	systemdWebUIUnit  = "backupload-webui.service"
	systemdSyncUnit   = "backupload-sync.service"
	systemdSyncTimer  = "backupload-sync.timer"
	systemdDocsURL    = "https://github.com/nov12/backupload"
	systemdUnitHeader = "# " + Marker + "\n"
)

type systemd struct {
	sys System
}

func (*systemd) Name() string { return "systemd" }

// Defaults keeps spec: systemd units use the system time zone.
func (*systemd) Defaults(spec Spec) Spec { return spec }

func unitPath(unit string) string { return systemdDir + "/" + unit }

var systemdSafe = regexp.MustCompile(`^[A-Za-z0-9_@+=:,./-]+$`)

// systemdQuote quotes one word of a unit file command line or assignment:
// systemd expands %specifiers and $VARIABLES, and splits at spaces.
func systemdQuote(s string) string {
	if systemdSafe.MatchString(s) {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$")
	return `"` + r.Replace(s) + `"`
}

func systemdCommand(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = systemdQuote(arg)
	}
	return strings.Join(quoted, " ")
}

// serviceExtras are the User= and Environment= lines of a unit.
func serviceExtras(spec Spec) string {
	var b strings.Builder
	if spec.User != "" {
		fmt.Fprintf(&b, "User=%s\n", spec.User)
	}
	if spec.TZ != "" {
		fmt.Fprintf(&b, "Environment=%s\n", systemdQuote("TZ="+spec.TZ))
	}
	return b.String()
}

func (m *systemd) Plan(spec Spec) Plan {
	var plan Plan
	var enable []string
	if len(spec.Times) > 0 {
		var calendar strings.Builder
		for _, t := range spec.Times {
			hour, minute := clock(t)
			fmt.Fprintf(&calendar, "OnCalendar=*-*-* %02d:%02d:00", hour, minute)
			if spec.TZ != "" {
				calendar.WriteString(" " + spec.TZ)
			}
			calendar.WriteString("\n")
		}
		plan.Files = append(plan.Files,
			File{Path: unitPath(systemdRunUnit), Mode: 0o644, Content: systemdUnitHeader + `[Unit]
Description=backupload run
Documentation=` + systemdDocsURL + `
Wants=network-online.target
After=network-online.target

[Service]
Type=oneshot
ExecStart=` + systemdCommand(runArgs(spec)) + "\n" + serviceExtras(spec)},
			File{Path: unitPath(systemdTimerUnit), Mode: 0o644, Content: systemdUnitHeader + `[Unit]
Description=Scheduled backupload run
Documentation=` + systemdDocsURL + `

[Timer]
` + calendar.String() + `Persistent=true

[Install]
WantedBy=timers.target
`})
		enable = append(enable, systemdTimerUnit)
	}
	if spec.SyncEvery > 0 {
		// Counted from the end of the last sync, so a long one is never
		// followed by another right away. OnBootSec has passed when the timer
		// is installed, which starts the first sync at once.
		plan.Files = append(plan.Files,
			File{Path: unitPath(systemdSyncUnit), Mode: 0o644, Content: systemdUnitHeader + `[Unit]
Description=backupload sync
Documentation=` + systemdDocsURL + `
Wants=network-online.target
After=network-online.target

[Service]
Type=oneshot
ExecStart=` + systemdCommand(syncArgs(spec)) + "\n" + serviceExtras(spec)},
			File{Path: unitPath(systemdSyncTimer), Mode: 0o644, Content: systemdUnitHeader + `[Unit]
Description=Scheduled backupload sync
Documentation=` + systemdDocsURL + `

[Timer]
OnBootSec=1min
OnUnitInactiveSec=` + FormatInterval(spec.SyncEvery) + `
AccuracySec=5s

[Install]
WantedBy=timers.target
`})
		enable = append(enable, systemdSyncTimer)
	}
	if spec.WebUI {
		plan.Files = append(plan.Files, File{Path: unitPath(systemdWebUIUnit), Mode: 0o644, Content: systemdUnitHeader + `[Unit]
Description=backupload web UI
Documentation=` + systemdDocsURL + `
Wants=network-online.target
After=network-online.target

[Service]
ExecStart=` + systemdCommand(serveArgs(spec)) + `
Restart=on-failure
RestartSec=5s
` + serviceExtras(spec) + `
[Install]
WantedBy=multi-user.target
`})
		enable = append(enable, systemdWebUIUnit)
	}
	plan.Commands = append(plan.Commands, []string{"systemctl", "daemon-reload"})
	for _, unit := range enable {
		// restart, not start: a reinstall must apply changed units.
		plan.Commands = append(plan.Commands, []string{"systemctl", "enable", unit}, []string{"systemctl", "restart", unit})
	}
	return plan
}

func (m *systemd) Install(spec Spec, force bool) ([]string, error) {
	plan := m.Plan(spec)
	if err := m.sys.writeFiles(plan, force); err != nil {
		return nil, err
	}
	var stale []string
	if len(spec.Times) == 0 {
		stale = append(stale, systemdTimerUnit, systemdRunUnit)
	}
	if !spec.WebUI {
		stale = append(stale, systemdWebUIUnit)
	}
	if spec.SyncEvery == 0 {
		stale = append(stale, systemdSyncTimer, systemdSyncUnit)
	}
	removed, err := m.remove(stale)
	if err != nil {
		return removed, err
	}
	return removed, m.sys.runCommands(plan.Commands) // starts with daemon-reload
}

// writeFiles writes the files of plan, after checking that none of them is
// in the way.
func (s System) writeFiles(plan Plan, force bool) error {
	for _, f := range plan.Files {
		if installed, managed, _ := s.managed(f.Path); installed && !managed && !force && !f.Crontab {
			return fmt.Errorf("%s exists and was not written by backupload service install; remove it or use --force to replace it", f.Path)
		}
	}
	for _, f := range plan.Files {
		var err error
		if f.Crontab {
			err = s.updateCrontab(f.Path, f.Content)
		} else {
			err = s.writeManaged(f, force)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s System) runCommands(commands [][]string) error {
	for _, command := range commands {
		if err := s.run(command[0], command[1:]...); err != nil {
			return err
		}
	}
	return nil
}

func (m *systemd) Uninstall() ([]string, error) {
	removed, err := m.remove([]string{systemdTimerUnit, systemdSyncTimer, systemdWebUIUnit, systemdRunUnit, systemdSyncUnit})
	if len(removed) > 0 {
		err = errors.Join(err, m.sys.run("systemctl", "daemon-reload"))
	}
	return removed, err
}

// remove disables and deletes the managed units among units.
func (m *systemd) remove(units []string) ([]string, error) {
	var removed []string
	var errs []error
	for _, unit := range units {
		path := unitPath(unit)
		if _, managed, _ := m.sys.managed(path); !managed {
			continue
		}
		// A run or sync in progress is left to finish.
		if unit != systemdRunUnit && unit != systemdSyncUnit {
			if err := m.sys.run("systemctl", "disable", "--now", unit); err != nil {
				errs = append(errs, err)
			}
		}
		if ok, err := m.sys.removeManaged(path); err != nil {
			errs = append(errs, err)
		} else if ok {
			removed = append(removed, path)
		}
	}
	return removed, errors.Join(errs...)
}

func (m *systemd) Status() ([]Component, error) {
	run := m.unitComponent(ComponentRun, systemdTimerUnit)
	if run.Managed {
		_, _, service := m.sys.managed(unitPath(systemdRunUnit))
		run.Command = unitValue(service, "ExecStart")
		var calendars []string
		_, _, timer := m.sys.managed(unitPath(systemdTimerUnit))
		for _, line := range strings.Split(timer, "\n") {
			if value, ok := strings.CutPrefix(line, "OnCalendar="); ok {
				calendars = append(calendars, value)
			}
		}
		run.Schedule = strings.Join(calendars, ", ")
		if next, err := m.sys.Run("systemctl", "show", "--property=NextElapseUSecRealtime", "--value", systemdTimerUnit); err == nil && next != "" {
			run.Schedule += "; next run " + next
		}
	}
	web := m.unitComponent(ComponentWebUI, systemdWebUIUnit)
	if web.Managed {
		_, _, unit := m.sys.managed(unitPath(systemdWebUIUnit))
		web.Command = unitValue(unit, "ExecStart")
	}
	sync := m.unitComponent(ComponentSync, systemdSyncTimer)
	if sync.Managed {
		_, _, service := m.sys.managed(unitPath(systemdSyncUnit))
		sync.Command = unitValue(service, "ExecStart")
		_, _, timer := m.sys.managed(unitPath(systemdSyncTimer))
		sync.Schedule = unitValue(timer, "OnUnitInactiveSec") + " after the last sync"
	}
	return []Component{run, web, sync}, nil
}

func (m *systemd) unitComponent(name, unit string) Component {
	c := Component{Name: name, Path: unitPath(unit)}
	c.Installed, c.Managed, _ = m.sys.managed(c.Path)
	if !c.Installed {
		return c
	}
	enabled, _ := m.sys.Run("systemctl", "is-enabled", unit) // non-zero exit when disabled
	active, _ := m.sys.Run("systemctl", "is-active", unit)
	c.Enabled, c.Active = enabled == "enabled", active == "active"
	c.State = strings.TrimSpace(enabled + ", " + active)
	return c
}

// unitValue returns the value of the first key= line of a unit file.
func unitValue(unit, key string) string {
	for _, line := range strings.Split(unit, "\n") {
		if value, ok := strings.CutPrefix(line, key+"="); ok {
			return value
		}
	}
	return ""
}
