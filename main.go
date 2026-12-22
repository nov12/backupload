package main

import (
	_ "embed"
	"os"
	_ "time/tzdata" // embed IANA timezone database for systems without /usr/share/zoneinfo (e.g. OpenWRT)

	"github.com/nov12/backupload/internal/cli"
)

// exampleConfig is the commented example shipped in every release; `init` writes it.
//
//go:embed config.toml
var exampleConfig []byte

// main wires CLI execution and process exit handling.
func main() {
	cli.ExampleConfig = exampleConfig
	os.Exit(cli.NewApp(os.Stdout, os.Stderr).Main(os.Args[1:]))
}
