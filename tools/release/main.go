// Command release keeps the changelogs and GitHub Releases in step with the
// version in internal/cli/app.go. Run it from the repository root:
//
//	go run ./tools/release version          print the code version
//	go run ./tools/release check [vX.Y.Z]   both changelogs have matching sections for the version (default: the code version)
//	go run ./tools/release bump X.Y.Z       set the version and move the [Unreleased] entries into a dated section
//	go run ./tools/release notes vX.Y.Z     print the GitHub Release notes
//
// CI runs check on every push and publishes a release, with the notes
// printed by notes, whenever main carries a version without one; see
// "Releasing" in docs/development.md.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"
)

const (
	appFile     = "internal/cli/app.go"
	defaultRepo = "https://github.com/nov12/backupload"
)

const usage = `usage:
  go run ./tools/release version
  go run ./tools/release check [vX.Y.Z]
  go run ./tools/release bump X.Y.Z [-date YYYY-MM-DD]
  go run ./tools/release notes vX.Y.Z [-repo URL] [-target REV]`

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "release:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "version":
		version, err := readVersion(appFile)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, version)
		return err

	case "check":
		tag, err := tagArg(args[1:])
		if err != nil {
			return err
		}
		if _, err := loadSections(tag); err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "%s: CHANGELOG.md and CHANGELOG.zh-CN.md have matching sections\n", tag)
		return err

	case "bump":
		if len(args) < 2 {
			return errors.New(usage)
		}
		flags := flag.NewFlagSet("bump", flag.ContinueOnError)
		flags.SetOutput(stderr)
		date := flags.String("date", time.Now().Format("2006-01-02"), "release date written to the changelogs")
		if err := flags.Parse(args[2:]); err != nil {
			return err
		}
		return bump(args[1], *date, stdout, stderr)

	case "notes":
		if len(args) < 2 {
			return errors.New(usage)
		}
		flags := flag.NewFlagSet("notes", flag.ContinueOnError)
		flags.SetOutput(stderr)
		opts := notesOptions{tag: args[1]}
		flags.StringVar(&opts.repo, "repo", defaultRepo, "repository URL for links")
		flags.StringVar(&opts.target, "target", "", "commit being released (default: the tag if it exists, else HEAD)")
		if err := flags.Parse(args[2:]); err != nil {
			return err
		}
		notes, err := buildNotes(opts)
		if err != nil {
			return err
		}
		_, err = io.WriteString(stdout, notes)
		return err
	}
	return errors.New(usage)
}

// tagArg returns the tag given on the command line, or the code version's.
func tagArg(args []string) (string, error) {
	if len(args) > 0 {
		if _, err := tagVersion(args[0]); err != nil {
			return "", err
		}
		return args[0], nil
	}
	version, err := readVersion(appFile)
	if err != nil {
		return "", err
	}
	return "v" + version, nil
}
