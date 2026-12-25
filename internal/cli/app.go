package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// version can be overridden at build time (release builds inject the git tag):
//
//	go build -ldflags "-X github.com/nov12/backupload/internal/cli.version=1.2.3"
var version = "0.2.0"

// ExampleConfig is the commented example configuration written by `init`.
// main sets it from the config.toml shipped in every release.
var ExampleConfig []byte

// App is the CLI entry point.
type App struct {
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer

	// Hooks for tests; nil means the real thing.
	services *serviceHost
	updates  updateSource
	daemons  *daemonHost
}

// NewApp creates a new CLI application instance.
func NewApp(stdout, stderr io.Writer) *App {
	return &App{stdin: os.Stdin, stdout: stdout, stderr: stderr}
}

// globalOptions are the flags given before the command. Commands that read
// the configuration accept -c after the command name too.
type globalOptions struct {
	config string
}

const defaultConfigPath = "config.toml"

// command is one subcommand. The framework parses its flags (also after
// positional arguments), enforces the number of positional arguments and
// prints its help, so no command can silently ignore an argument.
type command struct {
	name    string
	args    string // positional synopsis, e.g. "[task...]"; "" when it takes none
	minArgs int
	maxArgs int // -1 for any number
	summary string
	details string // help text after the flags
	config  bool   // takes -c / --config
	webui   bool   // only works in the backupload-webui flavour
	// deprecated names the replacement of a command being retired. It keeps
	// working, warns on every use and is listed under "Deprecated" in the
	// help, so scripts get a release or more to switch; see
	// docs/development.md.
	deprecated string
	sub        []*command
	// setup defines the flags on fs and returns the function that runs the
	// command with the positional arguments.
	setup func(app *App, fs *flagSet, opts *globalOptions) func(args []string) error
}

// commands lists every command in the order of the help text.
func commands() []*command {
	return []*command{
		initCommand(),
		validateCommand(),
		planCommand(),
		runCommand(),
		statusCommand(),
		decryptCommand(),
		serviceCommand(),
		daemonCommand(),
		upgradeCommand(),
		serveCommand(),
		hashPasswordCommand(),
		versionCommand(),
		helpCommand(),
		showCommand(),
	}
}

func findCommand(list []*command, name string) *command {
	for _, cmd := range list {
		if cmd.name == name {
			return cmd
		}
	}
	return nil
}

// usageError is a mistake on the command line: exit code 2.
type usageError struct {
	command string // e.g. "run" or "service install"; "" for the global flags
	err     error
}

func (e *usageError) Error() string {
	if e.command == "" {
		return e.err.Error()
	}
	return e.command + ": " + e.err.Error()
}

func (e *usageError) Unwrap() error { return e.err }

func usageErrorf(command, format string, args ...any) error {
	return &usageError{command: command, err: fmt.Errorf(format, args...)}
}

// exitError ends the program with code without printing anything more, for
// commands that already reported the outcome (e.g. status).
type exitError struct {
	code int
}

func (e *exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

// Exit codes.
const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
)

// Main runs the CLI, reports an error on stderr and returns the exit code.
func (app *App) Main(args []string) int {
	err := app.Run(args)
	if err == nil {
		return exitOK
	}
	var exit *exitError
	if errors.As(err, &exit) {
		return exit.code
	}
	fmt.Fprintln(app.stderr, "Error:", err)
	var usage *usageError
	if errors.As(err, &usage) {
		if usage.command != "" {
			fmt.Fprintf(app.stderr, "Run 'backupload help %s' for usage.\n", usage.command)
		} else {
			fmt.Fprintln(app.stderr, "Run 'backupload help' for usage.")
		}
		return exitUsage
	}
	return exitFailure
}

// Run parses the global flags and runs the command.
func (app *App) Run(args []string) error {
	root := newFlagSet("backupload")
	opts := &globalOptions{}
	root.stringVar(&opts.config, "c", "config", "<path>", defaultConfigPath, "Path to the configuration file (default ./config.toml)")
	var showVersion bool
	root.boolVar(&showVersion, "", "version", false, "Print the version")
	// Global flags end at the command name.
	if err := root.fs.Parse(args); err != nil {
		if isHelp(err) {
			app.printRootHelp(app.stdout)
			return nil
		}
		return &usageError{err: err}
	}
	if showVersion {
		return app.printVersion()
	}
	rest := root.fs.Args()
	if len(rest) == 0 {
		app.printRootHelp(app.stdout)
		return nil
	}
	cmd := findCommand(commands(), rest[0])
	if cmd == nil {
		return &usageError{err: fmt.Errorf("unknown command %q", rest[0])}
	}
	return app.execute(cmd, []string{cmd.name}, rest[1:], opts)
}

func (app *App) execute(cmd *command, path []string, args []string, opts *globalOptions) error {
	name := strings.Join(path, " ")
	if len(cmd.sub) > 0 {
		if len(args) == 0 {
			return usageErrorf(name, "missing subcommand (%s)", subcommandNames(cmd))
		}
		if args[0] == "-h" || args[0] == "--help" || args[0] == "-help" || args[0] == "help" {
			app.printCommandHelp(app.stdout, cmd, path, nil)
			return nil
		}
		sub := findCommand(cmd.sub, args[0])
		if sub == nil {
			return usageErrorf(name, "unknown subcommand %q (%s)", args[0], subcommandNames(cmd))
		}
		return app.execute(sub, append(path, sub.name), args[1:], opts)
	}

	fs, run := cmd.flags(app, name, opts)
	positional, err := fs.parse(args)
	if isHelp(err) {
		app.printCommandHelp(app.stdout, cmd, path, fs)
		return nil
	}
	if err != nil {
		return &usageError{command: name, err: err}
	}
	if len(positional) < cmd.minArgs {
		return usageErrorf(name, "missing argument %s", cmd.args)
	}
	if cmd.maxArgs >= 0 && len(positional) > cmd.maxArgs {
		extra := positional[cmd.maxArgs]
		if cmd.config && strings.HasSuffix(extra, ".toml") {
			return usageErrorf(name, "unexpected argument %q; to use it as the config file: backupload -c %s %s", extra, quote(extra), name)
		}
		return usageErrorf(name, "unexpected argument %q", extra)
	}
	if cmd.deprecated != "" {
		fmt.Fprintf(app.stderr, "WARNING: 'backupload %s' is deprecated and will be removed in a later release; use: %s\n", name, cmd.deprecated)
	}
	return run(positional)
}

// flags builds the flag set of cmd; opts is copied, so -c after the command
// only affects this command.
func (cmd *command) flags(app *App, name string, opts *globalOptions) (*flagSet, func([]string) error) {
	fs := newFlagSet(name)
	local := *opts
	if cmd.config {
		fs.stringVar(&local.config, "c", "config", "<path>", opts.config, "Path to the configuration file (default ./config.toml)")
	}
	return fs, cmd.setup(app, fs, &local)
}

func subcommandNames(cmd *command) string {
	var names []string
	for _, sub := range cmd.sub {
		names = append(names, sub.name)
	}
	return strings.Join(names, ", ")
}

func (cmd *command) displaySummary() string {
	if cmd.webui && buildVariant == "" {
		return cmd.summary + " (backupload-webui only)"
	}
	return cmd.summary
}

// printRootHelp prints global usage and the commands.
func (app *App) printRootHelp(w io.Writer) {
	fmt.Fprint(w, `backupload - archive, encrypt and upload backups

Usage:
  backupload [-c <path>] <command> [flags] [arguments]

Commands:
`)
	list := commands()
	width := 0
	for _, cmd := range list {
		width = max(width, len(cmd.name))
	}
	var deprecated []*command
	for _, cmd := range list {
		if cmd.deprecated != "" {
			deprecated = append(deprecated, cmd)
			continue
		}
		fmt.Fprintf(w, "  %-*s  %s\n", width, cmd.name, cmd.displaySummary())
	}
	if len(deprecated) > 0 {
		fmt.Fprintln(w, "\nDeprecated (still work for now, will be removed in a later release):")
		for _, cmd := range deprecated {
			fmt.Fprintf(w, "  %-*s  use: %s\n", width, cmd.name, cmd.deprecated)
		}
	}
	fmt.Fprint(w, `
Global flags:
  -c, --config <path>  Path to the configuration file (default ./config.toml)
      --version        Print the version
  -h, --help           Show help

Exit codes: 0 success, 1 failure (status: something needs attention), 2 invalid command line.
Run 'backupload help <command>' for the flags and arguments of a command.
`)
}

// printCommandHelp prints the usage of one command; fs is nil for commands
// with subcommands.
func (app *App) printCommandHelp(w io.Writer, cmd *command, path []string, fs *flagSet) {
	name := "backupload " + strings.Join(path, " ")
	fmt.Fprintln(w, "Usage:")
	switch {
	case len(cmd.sub) > 0:
		fmt.Fprintf(w, "  %s <subcommand> [flags]\n", name)
	case cmd.args != "":
		fmt.Fprintf(w, "  %s [flags] %s\n", name, cmd.args)
	default:
		fmt.Fprintf(w, "  %s [flags]\n", name)
	}
	fmt.Fprintf(w, "\n%s.\n", cmd.displaySummary())
	if cmd.deprecated != "" {
		fmt.Fprintf(w, "\nDeprecated: it still works, but will be removed in a later release. Use: %s\n", cmd.deprecated)
	}
	if len(cmd.sub) > 0 {
		fmt.Fprintln(w, "\nSubcommands:")
		width := 0
		for _, sub := range cmd.sub {
			width = max(width, len(sub.name))
		}
		for _, sub := range cmd.sub {
			fmt.Fprintf(w, "  %-*s  %s\n", width, sub.name, sub.summary)
		}
		fmt.Fprintf(w, "\nRun '%s <subcommand> -h' for its flags.\n", name)
	}
	if fs != nil {
		var flags strings.Builder
		fs.printDefaults(&flags)
		if flags.Len() > 0 {
			fmt.Fprintf(w, "\nFlags:\n%s", flags.String())
		}
	}
	if cmd.details != "" {
		fmt.Fprintf(w, "\n%s\n", strings.TrimSpace(cmd.details))
	}
}

func versionCommand() *command {
	return &command{
		name:    "version",
		summary: "Print the version",
		setup: func(app *App, _ *flagSet, _ *globalOptions) func([]string) error {
			return func([]string) error { return app.printVersion() }
		},
	}
}

func (app *App) printVersion() error {
	_, err := fmt.Fprintf(app.stdout, "backupload %s%s\n", version, buildVariant)
	return err
}

func helpCommand() *command {
	return &command{
		name:    "help",
		args:    "[command [subcommand]]",
		maxArgs: 2,
		summary: "Show help for a command",
		setup: func(app *App, _ *flagSet, opts *globalOptions) func([]string) error {
			return func(args []string) error {
				if len(args) == 0 {
					app.printRootHelp(app.stdout)
					return nil
				}
				list, path := commands(), []string{}
				var cmd *command
				for _, arg := range args {
					if cmd = findCommand(list, arg); cmd == nil {
						return usageErrorf("help", "unknown command %q", strings.Join(append(path, arg), " "))
					}
					path, list = append(path, cmd.name), cmd.sub
				}
				var fs *flagSet
				if len(cmd.sub) == 0 {
					fs, _ = cmd.flags(app, strings.Join(path, " "), opts)
				}
				app.printCommandHelp(app.stdout, cmd, path, fs)
				return nil
			}
		},
	}
}
