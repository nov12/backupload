package cli

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/nov12/backupload/internal/config"
	"github.com/nov12/backupload/internal/status"
)

func statusCommand() *command {
	return &command{
		name:    "status",
		args:    "[task...]",
		maxArgs: -1,
		summary: "Show the last result of every task and what is waiting for upload",
		config:  true,
		details: `Exit code 1 when an enabled task needs attention: its last run failed or was
interrupted, it never succeeded, archives wait for upload, or (with
--max-age) its last success is older than that. For sync tasks, PENDING
counts files instead of archives. Use it from monitoring, e.g.
  backupload status --max-age 26h || notify-send "backup needs attention"`,
		setup: func(app *App, fs *flagSet, opts *globalOptions) func([]string) error {
			format := "text"
			var maxAge time.Duration
			fs.stringVar(&format, "f", "format", "<text|json>", "text", "Output format")
			fs.durationVar(&maxAge, "", "max-age", "<duration>", 0, "Also report tasks whose last success is older, e.g. 26h or 2d")
			return func(args []string) error { return app.runStatus(opts.config, args, format, maxAge) }
		},
	}
}

func (app *App) runStatus(configPath string, names []string, format string, maxAge time.Duration) error {
	format, err := checkFormat(format)
	if err != nil {
		return &usageError{command: "status", err: err}
	}
	if maxAge < 0 {
		return usageErrorf("status", "--max-age must not be negative")
	}
	loaded, err := app.loadConfig(configPath)
	if err != nil {
		return err
	}
	selected, _, err := selectTasks(loaded, names)
	if err != nil {
		return &usageError{command: "status", err: err}
	}
	resolved, err := config.PreviewTasks(loaded)
	if err != nil {
		return err
	}
	now := time.Now()
	report := status.Collect(loaded, filterTasks(resolved, selected, true), now, maxAge)
	if format == "json" {
		err = writeJSON(app.stdout, report)
	} else {
		err = writeStatusText(app.stdout, report, now)
	}
	if err != nil {
		return err
	}
	if !report.OK {
		return &exitError{code: exitFailure}
	}
	return nil
}

func writeStatusText(w io.Writer, report status.Report, now time.Time) error {
	fmt.Fprintf(w, "Config:     %s\n", report.ConfigPath)
	fmt.Fprintf(w, "State file: %s\n", report.StateFile)
	switch {
	case report.LockErr != "":
		fmt.Fprintf(w, "Run:        unknown (%s)\n", report.LockErr)
	case report.Running:
		fmt.Fprintf(w, "Run:        in progress (%s); archives being uploaded show as pending\n", report.RunHolder)
	default:
		fmt.Fprintln(w, "Run:        none in progress")
	}
	for _, task := range report.Tasks {
		if task.Sync != nil && task.Sync.Running {
			fmt.Fprintf(w, "Sync:       %s in progress (%s)\n", task.Name, task.Sync.RunHolder)
		}
	}
	if report.StateErr != "" {
		fmt.Fprintf(w, "\nCannot read the state file: %s\n", report.StateErr)
	}
	fmt.Fprintln(w)

	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "TASK\tRESULT\tLAST RUN\tLAST SUCCESS\tPENDING")
	for _, task := range report.Tasks {
		var notes []string
		waiting := fmt.Sprint(task.Waiting())
		if task.Sync != nil {
			notes = append(notes, "sync")
			waiting = fmt.Sprintf("%d of %d files", task.Sync.PendingFiles, task.Sync.Files)
		}
		if !task.Enabled {
			notes = append(notes, "disabled")
		}
		name := task.Name
		if len(notes) > 0 {
			name += " (" + strings.Join(notes, ", ") + ")"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", name, task.Result, when(task.LastAttempt, now), when(task.LastSuccess, now), waiting)
	}
	if err := table.Flush(); err != nil {
		return err
	}

	var problems []string
	for _, task := range report.Tasks {
		for _, problem := range task.Problems {
			problems = append(problems, task.Name+": "+problem)
		}
		running := report.Running
		if task.Sync != nil {
			running = task.Sync.Running
		}
		if task.Waiting() > 0 && len(task.Problems) > 0 && !running {
			problems = append(problems, fmt.Sprintf("%s: retry the uploads with: backupload -c %s run --pending-only %s", task.Name, quote(report.ConfigPath), quote(task.Name)))
		}
	}
	if len(problems) > 0 {
		fmt.Fprintf(w, "\nNeeds attention:\n  %s\n", strings.Join(problems, "\n  "))
	}
	return nil
}

// when renders a timestamp with how long ago it was.
func when(t, now time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return fmt.Sprintf("%s (%s)", t.Local().Format("2006-01-02 15:04"), ago(now.Sub(t)))
}

func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}
