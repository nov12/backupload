package main

import (
	_ "embed"
	"os"
	"strings"
	"time"
	_ "time/tzdata" // embed IANA timezone database for systems without /usr/share/zoneinfo (e.g. OpenWRT)

	"github.com/nov12/backupload/internal/cli"
)

// exampleConfig is the commented example shipped in every release; `init` writes it.
//
//go:embed config.toml
var exampleConfig []byte

// main wires CLI execution and process exit handling.
func main() {
	useTZ(os.Getenv("TZ"))
	cli.ExampleConfig = exampleConfig
	os.Exit(cli.NewApp(os.Stdout, os.Stderr).Main(os.Args[1:]))
}

// useTZ makes TZ work on systems without their own time zone files. Go picks
// the local zone on first use, and a dependency (BurntSushi/toml) does that
// while packages are initialized, before time/tzdata has registered the
// embedded database: such systems would stay on UTC.
func useTZ(name string) {
	name = strings.TrimPrefix(name, ":")
	if name == "" {
		return // unset: /etc/localtime; empty: UTC
	}
	if zone, err := time.LoadLocation(name); err == nil {
		time.Local = zone
	}
}
