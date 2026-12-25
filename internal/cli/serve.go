//go:build webui

package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/nov12/backupload/internal/config"
	"github.com/nov12/backupload/internal/container"
	"github.com/nov12/backupload/internal/selfupdate"
	"github.com/nov12/backupload/internal/webui"
)

// buildVariant is appended to the version string.
const buildVariant = " (webui)"

// releaseAssetPrefix names the release packages of this flavour (see
// .goreleaser.yaml); upgrade installs the same flavour.
const releaseAssetPrefix = "backupload-webui"

// webUIServiceProblem says why `service install` cannot set up the web UI
// service with this config, or returns nil.
func webUIServiceProblem(cfg config.Config) error {
	return cfg.WebUI.ServeError()
}

func serveCommand() *command {
	return &command{
		name:    "serve",
		summary: "Start the web UI",
		webui:   true,
		config:  true,
		details: `Needs webui.username and webui.password_hash in the config (see hash-password).
To start it at boot, use: backupload service install`,
		setup: func(app *App, fs *flagSet, opts *globalOptions) func([]string) error {
			var listen string
			fs.stringVar(&listen, "l", "listen", "<host:port>", "", "Listen address (overrides webui.listen)")
			return func([]string) error { return app.runServe(opts.config, listen) }
		},
	}
}

// runServe starts the web UI and blocks until SIGINT/SIGTERM.
func (app *App) runServe(configPath, listen string) error {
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

	absConfig, err := filepath.Abs(configPath)
	if err != nil {
		return err
	}
	loaded, err := app.loadConfig(absConfig)
	if err != nil {
		return err
	}
	settings := loaded.WebUI
	if listen != "" {
		if _, _, err := net.SplitHostPort(listen); err != nil {
			return &usageError{command: "serve", err: fmt.Errorf("--listen %q must be host:port (e.g. 127.0.0.1:8080)", listen)}
		}
		settings.Listen = listen
	}
	if err := settings.ServeError(); err != nil {
		return fmt.Errorf("cannot start the web UI: %w", err)
	}
	switch {
	case settings.TLSEnabled() || isLoopbackListen(settings.Listen):
	case container.Image():
		// Loopback would not be reachable from outside the container.
		_, _ = fmt.Fprintln(app.stderr, "[INFO] web UI serves plain HTTP inside the container: publish its port on 127.0.0.1 of the host "+
			"(e.g. -p 127.0.0.1:8080:8080), behind an HTTPS reverse proxy, or set webui.tls_cert_file / webui.tls_key_file")
	default:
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

func hashPasswordCommand() *command {
	return &command{
		name:    "hash-password",
		summary: "Generate webui.password_hash for the config file",
		webui:   true,
		details: `Asks twice without echo on a terminal; otherwise reads one line from stdin:
  echo "$PW" | backupload hash-password`,
		setup: func(app *App, _ *flagSet, _ *globalOptions) func([]string) error {
			return func([]string) error { return app.runHashPassword() }
		},
	}
}

// runHashPassword prints a bcrypt hash for webui.password_hash.
func (app *App) runHashPassword() error {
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
	if file, ok := app.stdinTerminal(); ok {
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
	password, err := app.readSecretLine()
	if err != nil {
		return "", err
	}
	return password, webui.CheckPasswordPolicy(password)
}
