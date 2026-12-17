//go:build !webui

package cli

import "errors"

// buildVariant is appended to the version string.
const buildVariant = ""

// errNoWebUI is returned by the web UI commands in builds without the webui tag.
var errNoWebUI = errors.New("this build does not include the web UI; download a backupload-webui release or build with: go build -tags webui")

func (app *App) runServe(string, []string) error { return errNoWebUI }

func (app *App) runHashPassword([]string) error { return errNoWebUI }
