package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/config"
)

const helpConfig = `usage:
  kolo config set [--profile name] [--url URL] [--key KEY | --key -] [--default]
                  [--run CMD] [--dir DIR] [--ack-on-success[=false]] [--timeout 30m] [--no-daemon]
                  [--no-verify]
  kolo config show [--profile name]
  kolo config delete --profile name

set stores a profile. --key - reads the key from stdin (keeps it out of your
shell history). The key goes to the macOS Keychain (service "kolo", account
= profile) on macOS and to a 0600 file under ~/.config/kolo elsewhere
(KOLO_KEYSTORE=file|keychain overrides). After storing, set checks the key
with GET /api/v1/me unless --no-verify.

--run, --dir, --ack-on-success and --timeout configure kolo daemon for the
profile: --run is a shell command run (via /bin/sh -c) for each inbox item,
with the item JSON on stdin and in $AGORA_ITEM. --no-daemon removes it.

show prints each profile's URL and where its key is stored. It never prints
the key.
`

func cmdConfig(a *app, args []string) error {
	if len(args) == 0 {
		return usagef("config needs a subcommand: set, show or delete")
	}
	switch args[0] {
	case "set":
		return configSet(a, args[1:])
	case "show", "list", "ls":
		return configShow(a, args[1:])
	case "delete", "rm":
		return configDelete(a, args[1:])
	}
	return usagef("unknown config subcommand %q", args[0])
}

func (a *app) profileName(f *flags, file *config.File) string {
	name := a.profile
	if *f.profile != "" {
		name = *f.profile
	}
	return config.ProfileName(name, file)
}

func configSet(a *app, args []string) error {
	f := newFlags("config set")
	url := f.String("url", "", "server URL")
	key := f.String("key", "", "API key, or - to read it from stdin")
	makeDefault := f.Bool("default", false, "make this the default profile")
	run := f.String("run", "", "daemon command")
	dir := f.String("dir", "", "daemon working directory")
	ack := f.Bool("ack-on-success", false, "daemon acks items whose command exits 0")
	timeout := f.String("timeout", "", "daemon run timeout")
	noDaemon := f.Bool("no-daemon", false, "remove the daemon settings")
	noVerify := f.Bool("no-verify", false, "do not check the key with the server")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	set := map[string]bool{}
	f.Visit(func(fl *flagSetFlag) { set[fl.Name] = true })
	st, err := a.openStore()
	if err != nil {
		return err
	}
	file, err := st.Load()
	if err != nil {
		return err
	}
	name := a.profileName(f, file)
	if err := config.ValidProfile(name); err != nil {
		return usagef("%v", err)
	}
	if len(set) == 0 || (len(set) == 1 && set["profile"]) {
		return usagef("nothing to set")
	}
	p := file.Profiles[name]
	if p == nil {
		p = &config.Profile{}
	}
	if set["url"] {
		u, err := config.NormalizeURL(*url)
		if err != nil {
			return err
		}
		p.URL = u
	}
	var newKey string
	if set["key"] {
		newKey = strings.TrimSpace(*key)
		if newKey == "-" {
			if fi, ok := a.stdin.(*os.File); ok && isTerminal(fi) {
				fmt.Fprint(a.stderr, "Paste the API key and press Return: ")
			}
			line, err := bufio.NewReader(a.stdin).ReadString('\n')
			if err != nil && line == "" {
				return fmt.Errorf("reading the key from stdin: %w", err)
			}
			newKey = strings.TrimSpace(line)
		}
		if err := config.ValidKey(newKey); err != nil {
			return err
		}
	}
	if *noDaemon {
		p.Daemon = nil
	} else if set["run"] || set["dir"] || set["ack-on-success"] || set["timeout"] {
		d := p.Daemon
		if d == nil {
			d = &config.Daemon{}
		}
		if set["run"] {
			if strings.TrimSpace(*run) == "" {
				d.Run = nil
			} else {
				d.Run = config.Command{"/bin/sh", "-c", *run}
			}
		}
		if set["dir"] {
			dd := *dir
			if strings.HasPrefix(dd, "~/") {
				if h, err := os.UserHomeDir(); err == nil {
					dd = filepath.Join(h, dd[2:])
				}
			}
			if dd != "" {
				abs, err := filepath.Abs(dd)
				if err != nil {
					return err
				}
				if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
					return fmt.Errorf("--dir %s is not a directory", abs)
				}
				dd = abs
			}
			d.Dir = dd
		}
		if set["ack-on-success"] {
			d.AckOnSuccess = *ack
		}
		if set["timeout"] {
			if *timeout != "" {
				if _, err := time.ParseDuration(*timeout); err != nil {
					return usagef("--timeout: %v", err)
				}
			}
			d.Timeout = *timeout
		}
		if len(d.Run) == 0 {
			return usagef("the daemon needs --run")
		}
		p.Daemon = d
	}
	file.Profiles[name] = p
	if *makeDefault || len(file.Profiles) == 1 {
		if name != config.DefaultProfile || file.Default != "" {
			file.Default = name
		}
	}
	if newKey != "" {
		if err := st.Keys.Set(name, newKey); err != nil {
			return err
		}
	}
	if err := st.Save(file); err != nil {
		return err
	}
	a.printf("saved profile %q", name)
	if newKey != "" {
		a.printf(" (key in %s)", st.Keys.Kind())
	}
	a.printf("\n")
	if *noVerify || (newKey == "" && !set["url"]) {
		return nil
	}
	r, err := st.ResolveStored(file, name)
	if err != nil {
		if errors.Is(err, config.ErrNotConfigured) {
			return nil // URL or key still to come
		}
		return err
	}
	ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
	defer cancel()
	me, _, err := client.New(r.URL, r.Key).Whoami(ctx)
	if err != nil {
		fmt.Fprintf(a.stderr, "kolo: warning: could not verify the key: %v\n", err)
		return nil
	}
	describeMe(a, me)
	return nil
}

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func configShow(a *app, args []string) error {
	f := newFlags("config show")
	if _, err := f.parse(args); err != nil {
		return err
	}
	st, err := a.openStore()
	if err != nil {
		return err
	}
	file, err := st.Load()
	if err != nil {
		return err
	}
	current := a.profileName(f, file)
	names := make([]string, 0, len(file.Profiles))
	for n := range file.Profiles {
		names = append(names, n)
	}
	if !slices.Contains(names, current) {
		names = append(names, current)
	}
	slices.Sort(names)
	a.printf("config: %s\n", filepath.Join(st.Dir, "config.json"))
	for _, n := range names {
		if (a.profile != "" || *f.profile != "") && n != current {
			continue
		}
		p := file.Profiles[n]
		mark := " "
		if n == current {
			mark = "*"
		}
		a.printf("\n%s %s\n", mark, n)
		url := "(not set)"
		if p != nil && p.URL != "" {
			url = p.URL
		}
		a.printf("    url:  %s\n", url)
		k, err := st.Keys.Get(n)
		switch {
		case err == nil && k != "":
			a.printf("    key:  stored (%s)\n", st.Keys.Kind())
		case errors.Is(err, config.ErrNoKey):
			a.printf("    key:  (not set)\n")
		default:
			a.printf("    key:  unreadable: %v\n", err)
		}
		if p != nil && p.Daemon != nil {
			d := p.Daemon
			cmd := strings.Join(d.Run, " ")
			if len(d.Run) == 3 && d.Run[0] == "/bin/sh" {
				cmd = d.Run[2]
			}
			a.printf("    daemon: run %q in %s, ack_on_success=%v", cmd, orDefault(d.Dir, "~"), d.AckOnSuccess)
			if d.Timeout != "" {
				a.printf(", timeout %s", d.Timeout)
			}
			a.printf("\n")
		}
	}
	if v := os.Getenv("AGORA_URL"); v != "" {
		a.printf("\nAGORA_URL is set and overrides the URL: %s\n", v)
	}
	if os.Getenv("AGORA_KEY") != "" {
		a.printf("\nAGORA_KEY is set and overrides the stored key.\n")
	}
	return nil
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func configDelete(a *app, args []string) error {
	f := newFlags("config delete")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	name := *f.profile
	if name == "" {
		name = a.profile
	}
	if name == "" && len(pos) == 1 {
		name = pos[0]
	}
	if name == "" {
		return usagef("name the profile to delete with --profile")
	}
	st, err := a.openStore()
	if err != nil {
		return err
	}
	file, err := st.Load()
	if err != nil {
		return err
	}
	delete(file.Profiles, name)
	if file.Default == name {
		file.Default = ""
	}
	if err := st.Keys.Delete(name); err != nil {
		return err
	}
	if err := st.Save(file); err != nil {
		return err
	}
	a.printf("deleted profile %q\n", name)
	return nil
}
