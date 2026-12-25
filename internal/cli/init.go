package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/nov12/backupload/internal/container"
)

func initCommand() *command {
	return &command{
		name:    "init",
		summary: "Write a commented example configuration to the config path",
		config:  true,
		details: `The file is created with mode 0600, since it will hold passwords, and an
existing file is only replaced with --force. Relative paths in it are
relative to the directory of the file.

Example:
  sudo backupload -c /etc/backupload/config.toml init`,
		setup: func(app *App, fs *flagSet, opts *globalOptions) func([]string) error {
			var force bool
			fs.boolVar(&force, "", "force", false, "Replace an existing file")
			return func([]string) error { return app.runInit(opts.config, force) }
		},
	}
}

func (app *App) runInit(path string, force bool) error {
	if len(ExampleConfig) == 0 {
		return errors.New("this build has no example configuration")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(absolute), 0o700); err != nil {
		return err
	}
	mode := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if force {
		mode = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	file, err := os.OpenFile(absolute, mode, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s already exists; edit it, or replace it with --force", absolute)
	}
	if err != nil {
		return err
	}
	_, err = file.Write(ExampleConfig)
	if err == nil {
		err = file.Chmod(0o600) // also when --force replaced a more open file
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}

	command := "backupload"
	if path != defaultConfigPath {
		command += " -c " + quote(absolute)
	}
	schedule := command + " service install   (scheduled runs; as root)"
	if container.Image() {
		schedule = "Start the container: its default command, backupload daemon, does the scheduled runs."
	}
	_, err = fmt.Fprintf(app.stdout, `Wrote an example configuration to %s
Next:
  1. Edit it: storages, tasks and sources (every option is explained in the file).
  2. %s validate --remote
  3. %s run --dry-run
  4. %s
`, absolute, command, command, schedule)
	return err
}
