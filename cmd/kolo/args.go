package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// usageError is a mistake in the command line (exit 2).
type usageError struct{ msg string }

func (u usageError) Error() string { return u.msg }

func usagef(format string, args ...any) error { return usageError{fmt.Sprintf(format, args...)} }

// flags is a flag set that allows flags after positional arguments
// (`kolo post general --thread X hello`), "--" to end flags, and "-" as a
// positional argument.
type flags struct {
	*flag.FlagSet
	profile *string
}

func newFlags(name string) *flags {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	f := &flags{FlagSet: fs}
	f.profile = fs.String("profile", "", "profile to use (default: $KOLO_PROFILE, then the configured default)")
	return f
}

// parseHook, when set, is called by every flags.parse with the flag set and
// the parse error (nil, flag.ErrHelp or a usage error) in place of
// returning, and parse returns what it returns. kolo help --json and the
// tests use it to see a command's flags, or check a command line, without
// running the command (errParsedOnly). kolo runs one command per process,
// and the tests that set it don't run in parallel.
var parseHook func(f *flags, err error) error

// errParsedOnly is what parseHook returns to stop a command after parsing.
var errParsedOnly = errors.New("parsed only")

// parse returns the positional arguments.
func (f *flags) parse(args []string) ([]string, error) {
	pos, err := f.parse1(normalizeBoolValues(f, args))
	if parseHook != nil {
		return pos, parseHook(f, err)
	}
	return pos, err
}

// normalizeBoolValues turns "--switch true" and "--switch false" into
// "--switch=true" and "--switch=false" for the flag set's switches, which
// the flag package would otherwise read as the bare switch followed by a
// positional "true" (0056).
func normalizeBoolValues(f *flags, args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return append(out, args[i:]...)
		}
		out = append(out, a)
		if !strings.HasPrefix(a, "-") || a == "-" || strings.Contains(a, "=") || i+1 >= len(args) {
			continue
		}
		fl := f.Lookup(strings.TrimLeft(a, "-"))
		if fl == nil {
			continue
		}
		if bf, ok := fl.Value.(interface{ IsBoolFlag() bool }); !ok || !bf.IsBoolFlag() {
			i++ // a value flag's value, which may itself be "true"
			out = append(out, args[i])
			continue
		}
		switch strings.ToLower(args[i+1]) {
		case "true", "false":
			out[len(out)-1] = a + "=" + strings.ToLower(args[i+1])
			i++
		}
	}
	return out
}

func (f *flags) parse1(args []string) ([]string, error) {
	var rest []string
	for i, a := range args {
		if a == "--" {
			rest = args[i+1:]
			args = args[:i]
			break
		}
	}
	var pos []string
	for {
		if err := f.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, usageError{err.Error()}
		}
		args = f.Args()
		if len(args) == 0 {
			break
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
	return append(pos, rest...), nil
}

// list is a repeatable string flag.
type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

// parseTimeout accepts a Go duration ("90s", "5m") or a number of seconds.
// 0 means no timeout.
func parseTimeout(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" {
		return 0, nil
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		if n < 0 {
			return 0, fmt.Errorf("timeout must not be negative")
		}
		return time.Duration(n * float64(time.Second)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("timeout %q: use seconds (30) or a duration (90s, 5m)", s)
	}
	if d < 0 {
		return 0, fmt.Errorf("timeout must not be negative")
	}
	return d, nil
}

// splitGlobal pulls a leading --profile (or -profile, --profile=x) off the
// arguments before the command name.
func splitGlobal(args []string) (profile string, rest []string, err error) {
	for len(args) > 0 {
		a := args[0]
		switch {
		case a == "--profile" || a == "-profile":
			if len(args) < 2 {
				return "", nil, usagef("--profile needs a value")
			}
			profile, args = args[1], args[2:]
		case strings.HasPrefix(a, "--profile=") || strings.HasPrefix(a, "-profile="):
			profile, args = a[strings.Index(a, "=")+1:], args[1:]
		default:
			return profile, args, nil
		}
	}
	return profile, args, nil
}

type flagSetFlag = flag.Flag
