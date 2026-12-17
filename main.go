package main

import (
	"fmt"
	"os"

	"github.com/nov12/backupload/internal/cli"
	_ "time/tzdata" // embed IANA timezone database for systems without /usr/share/zoneinfo (e.g. OpenWRT)
)

// main wires CLI execution and process exit handling.
func main() {
	app := cli.NewApp(os.Stdout, os.Stderr)
	if err := app.Run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}
