package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/nov12/backupload/internal/config"
)

// flagSet wraps flag.FlagSet with what the standard package lacks: flags
// after positional arguments (`run docs --dry-run`), short and long names
// for one flag, and help text listing both.
type flagSet struct {
	fs    *flag.FlagSet
	specs []*flagSpec
}

type flagSpec struct {
	short, long string
	arg         string // value placeholder; "" for booleans
	usage       string
	hidden      bool
}

func newFlagSet(name string) *flagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard) // errors are returned, help is printed by us
	fs.Usage = func() {}
	return &flagSet{fs: fs}
}

func (f *flagSet) add(short, long, arg, usage string) *flagSpec {
	spec := &flagSpec{short: short, long: long, arg: arg, usage: usage}
	f.specs = append(f.specs, spec)
	return spec
}

func (f *flagSet) names(short, long string, define func(name string)) {
	if short != "" {
		define(short)
	}
	if long != "" {
		define(long)
	}
}

// stringVar defines a string flag; short may be "".
func (f *flagSet) stringVar(p *string, short, long, arg, value, usage string) *flagSpec {
	f.names(short, long, func(name string) { f.fs.StringVar(p, name, value, usage) })
	return f.add(short, long, arg, usage)
}

// boolVar defines a boolean flag; short may be "".
func (f *flagSet) boolVar(p *bool, short, long string, value bool, usage string) *flagSpec {
	f.names(short, long, func(name string) { f.fs.BoolVar(p, name, value, usage) })
	return f.add(short, long, "", usage)
}

// durationVar defines a duration flag that also accepts days ("2d").
func (f *flagSet) durationVar(p *time.Duration, short, long, arg string, value time.Duration, usage string) *flagSpec {
	*p = value
	f.names(short, long, func(name string) {
		f.fs.Func(name, usage, func(text string) error {
			d, err := config.ParseDuration(text)
			if err != nil {
				return err
			}
			*p = d
			return nil
		})
	})
	return f.add(short, long, arg, usage)
}

// listVar defines a flag that may be repeated and takes comma-separated values.
func (f *flagSet) listVar(p *[]string, short, long, arg, usage string) *flagSpec {
	f.names(short, long, func(name string) {
		f.fs.Func(name, usage, func(text string) error {
			for _, item := range strings.Split(text, ",") {
				if item = strings.TrimSpace(item); item != "" {
					*p = append(*p, item)
				}
			}
			return nil
		})
	})
	return f.add(short, long, arg, usage)
}

// parse parses flags anywhere among args and returns the positional
// arguments. Everything after "--" is positional.
func (f *flagSet) parse(args []string) ([]string, error) {
	var positional, rest []string
	for i, arg := range args {
		if arg == "--" {
			args, rest = args[:i], args[i+1:]
			break
		}
	}
	for {
		if err := f.fs.Parse(args); err != nil {
			return nil, err
		}
		args = f.fs.Args()
		if len(args) == 0 {
			return append(positional, rest...), nil
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

// printDefaults lists the visible flags.
func (f *flagSet) printDefaults(w io.Writer) {
	var lines [][2]string
	width := 0
	for _, spec := range f.specs {
		if spec.hidden {
			continue
		}
		var name string
		switch {
		case spec.short != "" && spec.long != "":
			name = "-" + spec.short + ", --" + spec.long
		case spec.short != "":
			name = "-" + spec.short
		default:
			name = "    --" + spec.long
		}
		if spec.arg != "" {
			name += " " + spec.arg
		}
		width = max(width, len(name))
		lines = append(lines, [2]string{name, spec.usage})
	}
	for _, line := range lines {
		fmt.Fprintf(w, "  %-*s  %s\n", width, line[0], line[1])
	}
}

// isHelp reports the error of -h / --help.
func isHelp(err error) bool { return errors.Is(err, flag.ErrHelp) }
