package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"
)

// stdinTerminal returns stdin when it is an interactive terminal.
func (app *App) stdinTerminal() (*os.File, bool) {
	file, ok := app.stdin.(*os.File)
	return file, ok && term.IsTerminal(int(file.Fd()))
}

// readSecretLine reads one line from a non-terminal stdin (e.g. a pipe).
func (app *App) readSecretLine() (string, error) {
	line, err := bufio.NewReader(app.stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// readPassword asks once without echo on a terminal, or reads one line from
// stdin otherwise.
func (app *App) readPassword(prompt string) (string, error) {
	if file, ok := app.stdinTerminal(); ok {
		return promptHidden(app.stderr, file, prompt)
	}
	return app.readSecretLine()
}

func promptHidden(out io.Writer, in *os.File, prompt string) (string, error) {
	_, _ = fmt.Fprint(out, prompt)
	data, err := term.ReadPassword(int(in.Fd()))
	_, _ = fmt.Fprintln(out)
	if err != nil {
		return "", err
	}
	return string(data), nil
}
