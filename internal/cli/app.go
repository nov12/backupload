package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/nov12/backupload/internal/config"
	"github.com/nov12/backupload/internal/runner"
)

// version can be overridden at build time (release builds inject the git tag):
//
//	go build -ldflags "-X github.com/nov12/backupload/internal/cli.version=1.2.3"
var version = "0.1.0"

// App is the CLI entry point.
type App struct {
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
}

// NewApp creates a new CLI application instance.
func NewApp(stdout, stderr io.Writer) *App {
	return &App{stdin: os.Stdin, stdout: stdout, stderr: stderr}
}

// Run parses global flags and dispatches subcommands.
func (app *App) Run(args []string) error {
	root := flag.NewFlagSet("backupload", flag.ContinueOnError)
	root.SetOutput(app.stderr)

	configPath := root.String("c", "config.toml", "Path to configuration file")
	root.StringVar(configPath, "config", "config.toml", "Path to configuration file")
	help := root.Bool("h", false, "Show help")
	root.BoolVar(help, "help", false, "Show help")

	if err := root.Parse(args); err != nil {
		return err
	}
	if *help {
		app.printRootHelp()
		return nil
	}

	rest := root.Args()
	if len(rest) == 0 {
		app.printRootHelp()
		return nil
	}

	command := rest[0]
	commandArgs := rest[1:]

	switch command {
	case "help":
		app.printRootHelp()
		return nil
	case "version":
		_, err := fmt.Fprintf(app.stdout, "backupload %s%s\n", version, buildVariant)
		return err
	case "validate":
		return app.runValidate(*configPath, commandArgs)
	case "show":
		return app.runShow(*configPath, commandArgs)
	case "plan":
		return app.runPlan(*configPath, commandArgs)
	case "run":
		return app.runExecute(*configPath, commandArgs)
	case "serve":
		return app.runServe(*configPath, commandArgs)
	case "hash-password":
		return app.runHashPassword(commandArgs)
	default:
		app.printRootHelp()
		return fmt.Errorf("unknown command %q", command)
	}
}

// loadConfig loads the config and prints its warnings.
func (app *App) loadConfig(configPath string) (config.Config, error) {
	loaded, err := config.Load(configPath)
	if err != nil {
		return config.Config{}, err
	}
	for _, w := range loaded.Warnings {
		_, _ = fmt.Fprintf(app.stderr, "WARNING: %s\n", w)
	}
	return loaded, nil
}

// runValidate loads and validates the configuration file.
func (app *App) runValidate(configPath string, args []string) error {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	fs.SetOutput(app.stderr)
	subConfig := fs.String("c", configPath, "Path to configuration file")
	fs.StringVar(subConfig, "config", configPath, "Path to configuration file")
	if err := fs.Parse(args); err != nil {
		return err
	}

	loaded, err := app.loadConfig(*subConfig)
	if err != nil {
		return err
	}

	_, err = fmt.Fprintf(
		app.stdout,
		"Configuration is valid: %d task(s), %d storage target(s)\n",
		len(loaded.Tasks),
		len(loaded.Storage),
	)
	return err
}

// runShow prints parsed and resolved configuration. Secrets are never printed.
func (app *App) runShow(configPath string, args []string) error {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	fs.SetOutput(app.stderr)
	subConfig := fs.String("c", configPath, "Path to configuration file")
	fs.StringVar(subConfig, "config", configPath, "Path to configuration file")
	format := fs.String("f", "text", "Output format: text or json")
	fs.StringVar(format, "format", "text", "Output format: text or json")
	if err := fs.Parse(args); err != nil {
		return err
	}

	loaded, err := app.loadConfig(*subConfig)
	if err != nil {
		return err
	}

	resolved, err := config.PreviewTasks(loaded)
	if err != nil {
		return err
	}

	switch strings.ToLower(strings.TrimSpace(*format)) {
	case "text":
		_, err := io.WriteString(app.stdout, FormatSummary(loaded, resolved))
		return err
	case "json":
		encoder := json.NewEncoder(app.stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(resolved)
	default:
		return errors.New("unsupported format, expected text or json")
	}
}

// runPlan prints an execution plan for enabled tasks.
func (app *App) runPlan(configPath string, args []string) error {
	fs := flag.NewFlagSet("plan", flag.ContinueOnError)
	fs.SetOutput(app.stderr)
	subConfig := fs.String("c", configPath, "Path to configuration file")
	fs.StringVar(subConfig, "config", configPath, "Path to configuration file")
	includeDisabled := fs.Bool("a", false, "Include disabled tasks in output")
	fs.BoolVar(includeDisabled, "all", false, "Include disabled tasks in output")
	if err := fs.Parse(args); err != nil {
		return err
	}

	loaded, err := app.loadConfig(*subConfig)
	if err != nil {
		return err
	}

	resolved, err := config.PreviewTasks(loaded)
	if err != nil {
		return err
	}

	_, err = io.WriteString(app.stdout, FormatPlan(resolved, *includeDisabled))
	return err
}

// runExecute performs real backup execution.
func (app *App) runExecute(configPath string, args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(app.stderr)
	subConfig := fs.String("c", configPath, "Path to configuration file")
	fs.StringVar(subConfig, "config", configPath, "Path to configuration file")
	dryRun := fs.Bool("n", false, "Build archives into work_dir/dry-run without uploading or changing state")
	fs.BoolVar(dryRun, "dry-run", false, "Build archives into work_dir/dry-run without uploading or changing state")
	taskList := fs.String("t", "", "Comma-separated task names to run")
	fs.StringVar(taskList, "tasks", "", "Comma-separated task names to run")
	keepGoing := fs.Bool("k", true, "Keep running other tasks when one task fails (default)")
	fs.BoolVar(keepGoing, "keep-going", true, "Keep running other tasks when one task fails (default)")
	failFast := fs.Bool("fail-fast", false, "Stop at the first failed task")
	verbose := fs.Bool("v", false, "Force debug log level for this run")
	fs.BoolVar(verbose, "verbose", false, "Force debug log level for this run")
	pendingOnly := fs.Bool("p", false, "Only upload archives already in pending_dir; do not build new archives")
	fs.BoolVar(pendingOnly, "pending-only", false, "Only upload archives already in pending_dir; do not build new archives")
	if err := fs.Parse(args); err != nil {
		return err
	}

	loaded, err := app.loadConfig(*subConfig)
	if err != nil {
		return err
	}

	onlyTasks := make(map[string]struct{})
	for _, item := range strings.Split(strings.TrimSpace(*taskList), ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		onlyTasks[item] = struct{}{}
	}
	if err := checkTaskNames(loaded, onlyTasks); err != nil {
		return err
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
	if *verbose {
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

	return executor.Run(ctx, loaded, runner.RunOptions{
		OnlyTasks:       onlyTasks,
		DryRun:          *dryRun,
		ContinueOnError: *keepGoing && !*failFast,
		PendingOnly:     *pendingOnly,
	})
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

// checkTaskNames rejects --tasks entries that match no configured task.
func checkTaskNames(cfg config.Config, only map[string]struct{}) error {
	known := make(map[string]struct{}, len(cfg.Tasks))
	for _, task := range cfg.Tasks {
		known[task.Name] = struct{}{}
	}
	var unknown []string
	for name := range only {
		if _, ok := known[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return fmt.Errorf("unknown task(s) in --tasks: %s", strings.Join(unknown, ", "))
	}
	return nil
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

// FormatSummary renders the compact summary shown by `show` (and the web UI).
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
		fmt.Fprintf(&out, "- %s: %d source(s), %d target(s), enabled=%t\n", task.Name, len(task.Sources), len(task.Targets), task.Enabled)
	}
	return out.String()
}

// printRootHelp prints global usage and commands.
func (app *App) printRootHelp() {
	fmt.Fprint(app.stdout, `backupload - backup CLI

Usage:
  backupload [--config <path>] <command> [flags]

Global Flags:
  -c, --config string  Path to configuration file (default ./config.toml)

Commands:
  validate             Validate TOML configuration
  show                 Show parsed/resolved configuration (-f text|json)
  plan                 Print effective task plan (-a includes disabled tasks)
  run                  Execute backup tasks
  serve                Start the web UI (webui builds only, see README)
  hash-password        Generate webui.password_hash (webui builds only)
  version              Print application version

Run Flags:
  -t, --tasks a,b      Only run the given tasks
  -p, --pending-only   Only upload archives waiting in pending_dir, build nothing
  -n, --dry-run        Build archives into work_dir/dry-run; no upload, no state change
  -k, --keep-going     Keep running other tasks after a failure (default)
      --fail-fast      Stop at the first failed task
  -v, --verbose        Debug logging for this run
`)
}
