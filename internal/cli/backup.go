package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/nov12/backupload/internal/config"
	"github.com/nov12/backupload/internal/runner"
	"github.com/nov12/backupload/internal/service"
)

// loadConfig loads the config and prints its warnings.
func (app *App) loadConfig(configPath string) (config.Config, error) {
	if _, err := os.Stat(configPath); errors.Is(err, fs.ErrNotExist) {
		absolute, _ := filepath.Abs(configPath)
		create := "backupload init"
		if configPath != defaultConfigPath {
			create = "backupload -c " + quote(configPath) + " init"
		}
		return config.Config{}, fmt.Errorf("config file %s not found: choose one with -c <path>, or create one with: %s", absolute, create)
	}
	loaded, err := config.Load(configPath)
	if err != nil {
		return config.Config{}, err
	}
	for _, w := range loaded.Warnings {
		_, _ = fmt.Fprintf(app.stderr, "WARNING: %s\n", w)
	}
	return loaded, nil
}

// quote quotes a path for a command line shown to the user.
func quote(path string) string { return service.ShellQuote(path) }

// selectTasks checks task names given on the command line. Unknown names
// are an error, which callers report as a usage error (exit code 2). It also
// returns the named tasks that are disabled: run skips them, as before, but
// says so, since a task named explicitly must never be skipped silently.
func selectTasks(cfg config.Config, names []string) (selected map[string]struct{}, disabled []string, err error) {
	known := make(map[string]config.Task, len(cfg.Tasks))
	var all []string
	for _, task := range cfg.Tasks {
		known[task.Name] = task
		all = append(all, task.Name)
	}
	sort.Strings(all)
	selected = make(map[string]struct{}, len(names))
	var unknown []string
	for _, name := range names {
		task, ok := known[name]
		switch {
		case !ok:
			unknown = append(unknown, name)
		case task.Enabled != nil && !*task.Enabled:
			if _, dup := selected[name]; !dup {
				disabled = append(disabled, name)
			}
		}
		selected[name] = struct{}{}
	}
	if len(unknown) > 0 {
		return nil, nil, fmt.Errorf("unknown task(s): %s (configured: %s)", strings.Join(unknown, ", "), strings.Join(all, ", "))
	}
	return selected, disabled, nil
}

// filterTasks keeps the selected tasks (all when selected is empty) and,
// unless includeDisabled, only enabled ones; tasks named explicitly are
// always kept.
func filterTasks(resolved []config.ResolvedTask, selected map[string]struct{}, includeDisabled bool) []config.ResolvedTask {
	var kept []config.ResolvedTask
	for _, task := range resolved {
		_, named := selected[task.Name]
		switch {
		case len(selected) > 0 && !named:
		case !task.Enabled && !includeDisabled && !named:
		default:
			kept = append(kept, task)
		}
	}
	return kept
}

func validateCommand() *command {
	return &command{
		name:    "validate",
		summary: "Check the configuration and print warnings; --remote also connects to every upload target",
		config:  true,
		details: `--remote logs in to every target of the enabled tasks and looks up a file
there, so wrong addresses, passwords and missing buckets show up before the
first run. It only reads from network storages; local, NFS and SMB
directories get a temporary file that is removed right away.`,
		setup: func(app *App, fs *flagSet, opts *globalOptions) func([]string) error {
			var remote bool
			fs.boolVar(&remote, "r", "remote", false, "Also connect to every upload target of the enabled tasks")
			return func([]string) error { return app.runValidate(opts.config, remote) }
		},
	}
}

func (app *App) runValidate(configPath string, remote bool) error {
	loaded, err := app.loadConfig(configPath)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(app.stdout, "Configuration is valid: %d task(s), %d storage target(s)\n", len(loaded.Tasks), len(loaded.Storage)); err != nil {
		return err
	}
	if !remote {
		return nil
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	results, err := runner.CheckTargets(ctx, loaded, nil)
	failed := 0
	for _, result := range results {
		label := fmt.Sprintf("%s -> %s (%s) %s", result.Task, result.Target, result.Type, result.RemotePath)
		switch {
		case result.Err != nil:
			failed++
			fmt.Fprintf(app.stdout, "  FAIL  %s: %v\n", label, result.Err)
		case result.Note != "":
			fmt.Fprintf(app.stdout, "  ok    %s (%s)\n", label, result.Note)
		default:
			fmt.Fprintf(app.stdout, "  ok    %s\n", label)
		}
	}
	if err != nil {
		return err
	}
	if len(results) == 0 {
		fmt.Fprintln(app.stdout, "No upload targets in the enabled tasks.")
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d upload target(s) failed the check", failed, len(results))
	}
	return nil
}

func planCommand() *command {
	return &command{
		name:    "plan",
		args:    "[task...]",
		maxArgs: -1,
		summary: "Print what each task will do: resolved paths, archive settings, targets, timeouts and retries",
		config:  true,
		details: `Relative paths in the configuration are resolved against the directory of the
config file; plan shows the result. Tasks named as arguments are shown even
when disabled.`,
		setup: func(app *App, fs *flagSet, opts *globalOptions) func([]string) error {
			var all bool
			format := "text"
			fs.boolVar(&all, "a", "all", false, "Include disabled tasks")
			fs.stringVar(&format, "f", "format", "<text|json>", "text", "Output format")
			return func(args []string) error { return app.runPlan(opts.config, args, all, format) }
		},
	}
}

func (app *App) runPlan(configPath string, names []string, includeDisabled bool, format string) error {
	format, err := checkFormat(format)
	if err != nil {
		return &usageError{command: "plan", err: err}
	}
	loaded, err := app.loadConfig(configPath)
	if err != nil {
		return err
	}
	selected, _, err := selectTasks(loaded, names)
	if err != nil {
		return &usageError{command: "plan", err: err}
	}
	resolved, err := config.PreviewTasks(loaded)
	if err != nil {
		return err
	}
	tasks := filterTasks(resolved, selected, includeDisabled)
	if format == "json" {
		if tasks == nil {
			tasks = []config.ResolvedTask{}
		}
		return writeJSON(app.stdout, tasks)
	}
	_, err = io.WriteString(app.stdout, FormatPaths(loaded)+FormatPlan(tasks, true))
	return err
}

func checkFormat(format string) (string, error) {
	format = strings.ToLower(strings.TrimSpace(format))
	if format != "text" && format != "json" {
		return "", fmt.Errorf("unsupported format %q, expected text or json", format)
	}
	return format, nil
}

func writeJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

// showCommand is replaced by `plan -a`; it keeps working, with the same
// output as in 0.1.0, until a later release removes it.
func showCommand() *command {
	return &command{
		name:       "show",
		summary:    "Print a summary of the configuration",
		config:     true,
		deprecated: "plan -a (text) or plan -a -f json (same JSON as show -f json)",
		setup: func(app *App, fs *flagSet, opts *globalOptions) func([]string) error {
			format := "text"
			fs.stringVar(&format, "f", "format", "<text|json>", "text", "Output format")
			return func([]string) error {
				format, err := checkFormat(format)
				if err != nil {
					return &usageError{command: "show", err: err}
				}
				loaded, err := app.loadConfig(opts.config)
				if err != nil {
					return err
				}
				resolved, err := config.PreviewTasks(loaded)
				if err != nil {
					return err
				}
				if format == "json" {
					return writeJSON(app.stdout, resolved)
				}
				_, err = io.WriteString(app.stdout, FormatSummary(loaded, resolved))
				return err
			}
		},
	}
}

func runCommand() *command {
	return &command{
		name:    "run",
		args:    "[task...]",
		maxArgs: -1,
		summary: "Run tasks: every enabled one, or only the named ones",
		config:  true,
		details: `Examples:
  backupload run                   run every enabled task
  backupload run docs photos -n    dry run of two tasks
  backupload run --mode sync       only tasks with mode = "sync"
  backupload run --pending-only    only retry uploads that failed before

Archive tasks run first, then sync tasks. A sync task never waits for archive
tasks of another run; if the task itself is still being synced by one, it is
skipped, so it can be scheduled every few minutes.

Exit code 0 when every task succeeded, 1 otherwise.`,
		setup: func(app *App, fs *flagSet, opts *globalOptions) func([]string) error {
			var tasks []string
			var o runner.RunOptions
			var keepGoing, failFast, verbose bool
			fs.boolVar(&o.DryRun, "n", "dry-run", false, "Upload nothing and keep the state: build archives into work_dir/dry-run, list the files a sync would upload")
			fs.boolVar(&o.PendingOnly, "p", "pending-only", false, "Only retry earlier uploads: archives waiting in pending_dir, files a sync could not upload")
			fs.listVar(&tasks, "t", "tasks", "<a,b>", "Only run these tasks (same as naming them as arguments)")
			fs.stringVar(&o.Mode, "", "mode", "<archive|sync>", "", "Only run tasks of this mode")
			fs.boolVar(&failFast, "", "fail-fast", false, "Stop at the first failed task (default: run the others)")
			fs.boolVar(&verbose, "v", "verbose", false, "Debug logging for this run")
			// The default; kept so that old scripts with -k still work.
			fs.boolVar(&keepGoing, "k", "keep-going", true, "Keep running other tasks after a failure").hidden = true
			return func(args []string) error {
				o.ContinueOnError = keepGoing && !failFast
				names := append(tasks, args...)
				if o.Mode != "" && !slices.Contains(config.Modes, o.Mode) {
					return usageErrorf("run", "unknown --mode %q (one of: %s)", o.Mode, strings.Join(config.Modes, ", "))
				}
				if o.Mode != "" && len(names) > 0 {
					return usageErrorf("run", "use either task names or --mode, not both")
				}
				return app.runExecute(opts.config, names, o, verbose)
			}
		},
	}
}

// runExecute performs real backup execution.
func (app *App) runExecute(configPath string, names []string, options runner.RunOptions, verbose bool) error {
	loaded, err := app.loadConfig(configPath)
	if err != nil {
		return err
	}
	selected, disabled, err := selectTasks(loaded, names)
	if err != nil {
		return &usageError{command: "run", err: err}
	}
	options.OnlyTasks = selected
	if len(disabled) > 0 {
		_, _ = fmt.Fprintf(app.stderr, "WARNING: skipping disabled task(s) %s (enabled = false in the config)\n", strings.Join(disabled, ", "))
	}

	logWriter := io.Writer(app.stdout)
	if logPath := strings.TrimSpace(loaded.Global.LogFile); logPath != "" {
		logFile, err := runner.OpenLogFile(logPath)
		if err != nil {
			_, _ = fmt.Fprintf(app.stderr, "[WARN] cannot open log file %s: %v; fallback to stdout only\n", logPath, err)
		} else {
			defer logFile.Close()
			logWriter = io.MultiWriter(app.stdout, logFile)
		}
	}

	level := loaded.Global.LogLevel
	if verbose {
		level = "debug"
	}
	executor := runner.NewEngine(logWriter, level)

	// First Ctrl-C / SIGTERM: abort the current step and save state.
	// Second Ctrl-C: default behavior (immediate exit).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runDone := make(chan struct{})
	defer close(runDone)
	go func() {
		select {
		case <-runDone:
		case <-ctx.Done():
			stop()
			_, _ = fmt.Fprintln(app.stderr, "[WARN] interrupt received: aborting the current step and saving state (press Ctrl-C again to force quit)")
		}
	}()

	return executor.Run(ctx, loaded, options)
}

// FormatPaths renders where a configuration keeps its files, for `plan`.
func FormatPaths(loaded config.Config) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Config: %s\n", loaded.Path)
	if loaded.LegacyPaths {
		fmt.Fprintf(&out, "Relative paths: relative to the current directory %s (compatibility mode, see the warning)\n", loaded.PathBase)
	} else {
		fmt.Fprintf(&out, "Relative paths: relative to %s\n", loaded.Dir)
	}
	fmt.Fprintf(&out, "Work dir: %s\n", loaded.Global.WorkDir)
	fmt.Fprintf(&out, "State file: %s\n", loaded.Global.StateFile)
	if loaded.Global.LogFile != "" {
		fmt.Fprintf(&out, "Log file: %s\n", loaded.Global.LogFile)
	} else {
		fmt.Fprintln(&out, "Log file: none (output only goes to the console)")
	}
	out.WriteString("\n")
	return out.String()
}

// FormatPlan renders the execution plan shown by `plan` (and the web UI).
func FormatPlan(resolved []config.ResolvedTask, includeDisabled bool) string {
	var out strings.Builder
	for _, task := range resolved {
		if !includeDisabled && !task.Enabled {
			continue
		}

		fmt.Fprintf(&out, "Task %s\n", task.Name)
		fmt.Fprintf(&out, "  Enabled: %t\n", task.Enabled)
		fmt.Fprintf(&out, "  Sources: %s\n", strings.Join(task.Sources, ", "))
		if len(task.Exclude) > 0 {
			fmt.Fprintf(&out, "  Exclude: %s\n", strings.Join(task.Exclude, ", "))
		}
		if task.IsSync() {
			writeSyncPlan(&out, task)
			continue
		}
		fmt.Fprintf(&out, "  Archive: compress=%t format=%s encrypt=%t method=%s\n", task.Compress, task.ArchiveFormat, task.Encrypt, task.EncryptionMethod)
		fmt.Fprintf(&out, "  Unchanged: skip_upload_if_unchanged=%t quick_unchanged_check=%t full_check_interval=%s\n",
			task.SkipUploadIfUnchanged, task.QuickUnchangedCheck, displayInterval(task.FullCheckInterval.Duration))
		fmt.Fprintf(&out, "  Output: %s (keep %s)\n", filepath.Join(task.OutputDir, task.FileNameExample), task.KeepArchiveMode)
		fmt.Fprintf(&out, "  Pending: %s\n", task.PendingDir)
		for _, target := range task.Targets {
			if target.LocalPath != "" {
				fmt.Fprintf(&out, "  Upload: storage=%s type=%s remote=%s -> %s\n", target.Name, target.Type, target.ResolvedRemotePath, target.LocalPath)
			} else {
				fmt.Fprintf(&out, "  Upload: storage=%s type=%s remote=%s\n", target.Name, target.Type, target.ResolvedRemotePath)
			}
			fmt.Fprintf(&out, "          attempts=%d retry_delay=%s connect_timeout=%s upload_timeout=%s stall_timeout=%s check_remote_exists=%t\n",
				target.Retry, displayTimeout(target.RetryDelay.Duration), displayTimeout(target.ConnectTimeout.Duration),
				displayTimeout(target.UploadTimeout.Duration), displayTimeout(target.StallTimeout.Duration), target.CheckRemoteExists)
		}
	}
	return out.String()
}

// writeSyncPlan renders what is different for a task with mode = "sync".
func writeSyncPlan(out *strings.Builder, task config.ResolvedTask) {
	encryption := "encrypt=false"
	if task.Encrypt {
		encryption = fmt.Sprintf("encrypt=true method=%s", task.EncryptionMethod)
	}
	fmt.Fprintf(out, "  Mode: sync (every new or changed file on its own; nothing is deleted remotely) %s\n", encryption)
	fmt.Fprintf(out, "  Unchanged: quick_unchanged_check=%t full_check_interval=%s\n", task.QuickUnchangedCheck, displayInterval(task.FullCheckInterval.Duration))
	fmt.Fprintf(out, "  State: %s\n", task.SyncDir)
	for _, target := range task.Targets {
		fmt.Fprintf(out, "  Upload: storage=%s type=%s\n", target.Name, target.Type)
		for _, source := range task.Sources {
			base := filepath.Base(source)
			example := base + config.EncryptedSuffix(task) // a single file
			if info, err := os.Stat(source); err != nil || info.IsDir() {
				example = base + "/<path>" + config.EncryptedSuffix(task)
			}
			fmt.Fprintf(out, "          %s -> %s", source, path.Join("/", target.ResolvedRemotePath, example))
			if target.LocalPath != "" {
				fmt.Fprintf(out, " (%s)", filepath.Join(target.LocalPath, example))
			}
			out.WriteString("\n")
		}
		fmt.Fprintf(out, "          attempts=%d retry_delay=%s connect_timeout=%s upload_timeout=%s stall_timeout=%s\n",
			target.Retry, displayTimeout(target.RetryDelay.Duration), displayTimeout(target.ConnectTimeout.Duration),
			displayTimeout(target.UploadTimeout.Duration), displayTimeout(target.StallTimeout.Duration))
	}
}

// displayTimeout renders 0 as "unlimited".
func displayTimeout(d time.Duration) string {
	if d <= 0 {
		return "unlimited"
	}
	return d.String()
}

// displayInterval renders 0 as "off (never)".
func displayInterval(d time.Duration) string {
	if d <= 0 {
		return "off"
	}
	return config.FormatDuration(d)
}

// FormatSummary renders the compact summary shown by the web UI (and the
// deprecated `show`).
func FormatSummary(loaded config.Config, resolved []config.ResolvedTask) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Storages: %d\n", len(loaded.Storage))
	storageNames := make([]string, 0, len(loaded.Storage))
	for name := range loaded.Storage {
		storageNames = append(storageNames, name)
	}
	sort.Strings(storageNames)
	for _, name := range storageNames {
		fmt.Fprintf(&out, "- %s (%s)\n", name, loaded.Storage[name].Type)
	}

	fmt.Fprintf(&out, "Tasks: %d\n", len(resolved))
	for _, task := range resolved {
		mode := ""
		if task.IsSync() {
			mode = ", mode=sync"
		}
		fmt.Fprintf(&out, "- %s: %d source(s), %d target(s), enabled=%t%s\n", task.Name, len(task.Sources), len(task.Targets), task.Enabled, mode)
	}
	return out.String()
}
