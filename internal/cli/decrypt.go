package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/nov12/backupload/internal/config"
	"github.com/nov12/backupload/internal/runner"
)

type decryptOptions struct {
	output       string
	identity     string
	passwordFile string
	task         string
	force        bool
}

func decryptCommand() *command {
	return &command{
		name:    "decrypt",
		args:    "<file>",
		minArgs: 1,
		maxArgs: 1,
		summary: "Decrypt an archive or synced file that backupload encrypted (age or OpenSSL format)",
		config:  true,
		details: `The format is detected from the file itself. The password comes from
--password-file, from the task in the config file (--task), or is asked for (one
line from stdin when it is not a terminal). age files encrypted to an
age_recipient need the identity file made by age-keygen (-i).

The result is written next to the input without the .enc / .age suffix, and
only appears once decryption succeeded.

Examples:
  backupload decrypt docs_20261217.tar.gz.enc
  backupload decrypt --task docs docs_20261217.tar.gz.enc
  backupload decrypt -i key.txt -o - photos.tar.zst.age | tar --zstd -x
  find photos -name '*.age' -exec backupload decrypt -i key.txt {} \;    a synced directory`,
		setup: func(app *App, fs *flagSet, opts *globalOptions) func([]string) error {
			var o decryptOptions
			fs.stringVar(&o.output, "o", "output", "<path>", "", "Where to write the result; - for stdout")
			fs.stringVar(&o.identity, "i", "identity", "<file>", "", "age identity file (age-keygen) for files encrypted to an age_recipient")
			fs.stringVar(&o.passwordFile, "", "password-file", "<file>", "", "Read the password from this file")
			fs.stringVar(&o.task, "", "task", "<name>", "", "Use the password of this task from the config file")
			fs.boolVar(&o.force, "", "force", false, "Replace an existing output file")
			return func(args []string) error { return app.runDecrypt(opts.config, args[0], o) }
		},
	}
}

var encryptedSuffixes = map[string]string{runner.MethodOpenSSL: ".enc", runner.MethodAge: ".age"}

func (app *App) runDecrypt(configPath, input string, o decryptOptions) error {
	if o.passwordFile != "" && o.task != "" {
		return usageErrorf("decrypt", "use either --password-file or --task, not both")
	}
	file, err := os.Open(input)
	if err != nil {
		return err
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	header, _ := reader.Peek(runner.EncryptionHeaderSize)
	method := runner.EncryptionMethodOf(header)
	if method == "" {
		return fmt.Errorf("%s is not encrypted by backupload (neither age nor OpenSSL format)", input)
	}

	output := o.output
	if output == "" {
		suffix := encryptedSuffixes[method]
		if !strings.HasSuffix(input, suffix) || strings.TrimSuffix(filepath.Base(input), suffix) == "" {
			return usageErrorf("decrypt", "%s is %s-encrypted but does not end in %s; name the result with -o", input, method, suffix)
		}
		output = strings.TrimSuffix(input, suffix)
	}
	if output != "-" {
		if workDir, ok := insideWorkDir(filepath.Dir(output)); ok {
			return fmt.Errorf("%s is inside the work directory %s: the next run uploads files from its pending directories, "+
				"so a decrypted archive there would be uploaded unencrypted. Write it elsewhere with -o", output, workDir)
		}
		if _, err := os.Lstat(output); err == nil && !o.force {
			return fmt.Errorf("%s already exists; choose another name with -o, or replace it with --force", output)
		}
	}

	keys := runner.DecryptKeys{IdentityFile: o.identity}
	if method == runner.MethodOpenSSL || o.identity == "" {
		if keys.Password, err = app.decryptPassword(configPath, method, o); err != nil {
			return err
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if output == "-" {
		out := bufio.NewWriterSize(app.stdout, 1<<20)
		if err := runner.Decrypt(ctx, reader, out, method, keys); err != nil {
			return err
		}
		return out.Flush()
	}
	if err := writeFileAtomically(output, func(w io.Writer) error { return runner.Decrypt(ctx, reader, w, method, keys) }); err != nil {
		if errors.Is(err, runner.ErrWrongKey) {
			return fmt.Errorf("%w; nothing was written", err)
		}
		return err
	}
	_, err = fmt.Fprintf(app.stderr, "Decrypted %s (%s) to %s\n", input, method, output)
	return err
}

// insideWorkDir reports whether dir is a backupload work_dir or inside one,
// recognised by its run lock file (every run creates it).
func insideWorkDir(dir string) (string, bool) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "backupload.lock")); err == nil {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// decryptPassword finds the password for decrypt: from a file, from a task's
// configuration, or asked for.
func (app *App) decryptPassword(configPath, method string, o decryptOptions) (string, error) {
	switch {
	case o.passwordFile != "":
		data, err := os.ReadFile(o.passwordFile)
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(data), "\r\n"), nil
	case o.task != "":
		loaded, err := app.loadConfig(configPath)
		if err != nil {
			return "", err
		}
		if _, _, err := selectTasks(loaded, []string{o.task}); err != nil {
			return "", &usageError{command: "decrypt", err: err}
		}
		tasks, err := config.PreviewTasks(loaded)
		if err != nil {
			return "", err
		}
		for _, task := range tasks {
			if task.Name != o.task {
				continue
			}
			if method == runner.MethodAge && task.AgeRecipient != "" {
				return "", fmt.Errorf("task %s encrypts to age_recipient %s: decrypt with its identity file (-i key.txt)", task.Name, task.AgeRecipient)
			}
			if task.Password == "" {
				return "", fmt.Errorf("task %s has no encryption password in the config file", task.Name)
			}
			return task.Password, nil
		}
	}
	password, err := app.readPassword("Password: ")
	if err == nil && password == "" {
		err = errors.New("no password given")
	}
	return password, err
}

// writeFileAtomically writes path (mode 0600) through a temporary file in
// the same directory, renamed into place only when write succeeds.
func writeFileAtomically(path string, write func(io.Writer) error) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op after the rename
	buffered := bufio.NewWriterSize(tmp, 1<<20)
	err = write(buffered)
	if err == nil {
		err = buffered.Flush()
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
