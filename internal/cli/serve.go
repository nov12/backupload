//go:build webui

package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/nov12/backupload/internal/selfupdate"
	"github.com/nov12/backupload/internal/webui"
)

// buildVariant is appended to the version string.
const buildVariant = " (webui)"

// runServe starts the web UI and blocks until SIGINT/SIGTERM.
func (app *App) runServe(configPath string, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(app.stderr)
	subConfig := fs.String("c", configPath, "Path to configuration file")
	fs.StringVar(subConfig, "config", configPath, "Path to configuration file")
	listen := fs.String("l", "", "Listen address host:port (overrides webui.listen)")
	fs.StringVar(listen, "listen", "", "Listen address host:port (overrides webui.listen)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// Set only when a previous serve upgraded itself and re-executed this
	// binary; read (and delete) it before anything else can fail.
	var handoff *webui.Handoff
	if path := os.Getenv(webui.HandoffEnv); path != "" {
		_ = os.Unsetenv(webui.HandoffEnv)
		var err error
		if handoff, err = webui.ReadHandoff(path); err != nil {
			_, _ = fmt.Fprintf(app.stderr, "[WARN] %v\n", err)
		}
	}

	absConfig, err := filepath.Abs(*subConfig)
	if err != nil {
		return err
	}
	loaded, err := app.loadConfig(absConfig)
	if err != nil {
		return err
	}
	settings := loaded.WebUI
	if *listen != "" {
		if _, _, err := net.SplitHostPort(*listen); err != nil {
			return fmt.Errorf("--listen %q must be host:port (e.g. 127.0.0.1:8080)", *listen)
		}
		settings.Listen = *listen
	}
	if err := settings.ServeError(); err != nil {
		return fmt.Errorf("cannot start the web UI: %w", err)
	}
	if !settings.TLSEnabled() && !isLoopbackListen(settings.Listen) {
		_, _ = fmt.Fprintf(app.stderr, "[WARN] web UI listens on %s over plain HTTP: passwords and session cookies can be sniffed on the network. "+
			"Prefer 127.0.0.1 behind an HTTPS reverse proxy, or set webui.tls_cert_file / webui.tls_key_file\n", settings.Listen)
	}

	server, err := webui.New(webui.Options{
		ConfigPath:    absConfig,
		Settings:      settings,
		Version:       version,
		Log:           app.stdout,
		FormatSummary: FormatSummary,
		FormatPlan:    FormatPlan,
		Handoff:       handoff,
	})
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = server.ListenAndServe(ctx)
	var restart *webui.RestartRequest
	if !errors.As(err, &restart) {
		return err
	}
	stop()
	env := withoutEnv(os.Environ(), webui.HandoffEnv)
	if restart.Handoff != "" {
		env = append(env, webui.HandoffEnv+"="+restart.Handoff)
	}
	err = selfupdate.Restart(restart.Executable, env) // only returns on failure
	if restart.Handoff != "" {
		_ = os.Remove(restart.Handoff)
	}
	return fmt.Errorf("the upgrade is installed, but restarting into it failed: %w; start backupload serve again", err)
}

// withoutEnv drops every NAME=... entry from env.
func withoutEnv(env []string, name string) []string {
	kept := env[:0:0]
	for _, entry := range env {
		if !strings.HasPrefix(entry, name+"=") {
			kept = append(kept, entry)
		}
	}
	return kept
}

// isLoopbackListen reports whether a host:port only accepts local connections.
func isLoopbackListen(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// runHashPassword prints a bcrypt hash for webui.password_hash.
func (app *App) runHashPassword(args []string) error {
	fs := flag.NewFlagSet("hash-password", flag.ContinueOnError)
	fs.SetOutput(app.stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}

	password, err := app.readNewPassword()
	if err != nil {
		return err
	}
	hash, err := webui.HashPassword(password)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(app.stdout, hash); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(app.stderr, "Put it into config.toml:\n\n[webui]\nusername = \"admin\"\npassword_hash = \"<the line above>\"")
	return nil
}

// readNewPassword asks twice without echo on a terminal, or reads one line
// from stdin otherwise (e.g. `echo "$PW" | backupload hash-password`).
func (app *App) readNewPassword() (string, error) {
	if file, ok := app.stdin.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		first, err := promptHidden(app.stderr, file, "New web UI password: ")
		if err != nil {
			return "", err
		}
		if err := webui.CheckPasswordPolicy(first); err != nil {
			return "", err
		}
		second, err := promptHidden(app.stderr, file, "Repeat password: ")
		if err != nil {
			return "", err
		}
		if first != second {
			return "", errors.New("passwords do not match")
		}
		return first, nil
	}

	line, err := bufio.NewReader(app.stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	password := strings.TrimRight(line, "\r\n")
	return password, webui.CheckPasswordPolicy(password)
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
