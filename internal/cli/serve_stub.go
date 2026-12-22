//go:build !webui

package cli

import (
	"errors"

	"github.com/nov12/backupload/internal/config"
)

// buildVariant is appended to the version string.
const buildVariant = ""

// releaseAssetPrefix names the release packages of this flavour (see
// .goreleaser.yaml); upgrade installs the same flavour.
const releaseAssetPrefix = "backupload"

// errNoWebUI is returned by the web UI commands in builds without the webui tag.
var errNoWebUI = errors.New("this build does not include the web UI; download a backupload-webui release or build with: go build -tags webui")

// webUIServiceProblem: this flavour has no web UI to install as a service.
func webUIServiceProblem(config.Config) error { return errNoWebUI }

func serveCommand() *command {
	return &command{
		name:    "serve",
		summary: "Start the web UI",
		webui:   true,
		config:  true,
		setup: func(_ *App, fs *flagSet, _ *globalOptions) func([]string) error {
			var listen string
			fs.stringVar(&listen, "l", "listen", "<host:port>", "", "Listen address (overrides webui.listen)")
			return func([]string) error { return errNoWebUI }
		},
	}
}

func hashPasswordCommand() *command {
	return &command{
		name:    "hash-password",
		summary: "Generate webui.password_hash for the config file",
		webui:   true,
		setup: func(*App, *flagSet, *globalOptions) func([]string) error {
			return func([]string) error { return errNoWebUI }
		},
	}
}
