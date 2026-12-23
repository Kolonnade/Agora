package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Kolonnade/Agora/internal/system1"
)

const layaUsage = `usage: agora laya [-env FILE] [list | add ADDRESS | remove ADDRESS]

  list            show the Laya decision servers Agora uses, and test each one
  add ADDRESS     test a server, then use it (asks for its key if it needs one)
  remove ADDRESS  stop using a server

Agora asks the first server that is up, so add the fastest one first.
`

// layaServer is one entry of SYSTEM1_URL and SYSTEM1_KEY.
type layaServer struct{ url, key string }

// layaCmd edits SYSTEM1_URL and SYSTEM1_KEY in the server's settings file, so
// nobody has to by hand (docs/system1-routing.md). restart is called with the
// file's path after a change.
type layaCmd struct {
	in      io.Reader
	out     io.Writer
	restart func(path string, out io.Writer) error
}

func laya(args []string) error {
	return layaCmd{in: os.Stdin, out: os.Stdout, restart: restartAgora}.run(args)
}

func (c layaCmd) run(args []string) error {
	fs := flag.NewFlagSet("laya", flag.ContinueOnError)
	fs.SetOutput(c.out)
	fs.Usage = func() { fmt.Fprint(c.out, layaUsage) }
	envFile := fs.String("env", "", "the server's settings file")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	verb, rest := "list", fs.Args()
	if len(rest) > 0 {
		verb, rest = rest[0], rest[1:]
	}
	if want := map[string]int{"list": 0, "add": 1, "remove": 1}; !slices.Contains([]string{"list", "add", "remove"}, verb) || len(rest) != want[verb] {
		fs.Usage()
		return errors.New("laya: that isn't one of the commands above")
	}
	path, content, err := readServerEnv(*envFile)
	if err != nil {
		return err
	}
	servers := parseLaya(parseEnv(content))
	if verb == "list" {
		return c.list(servers)
	}
	addr, err := layaAddress(rest[0])
	if err != nil {
		return err
	}
	at := slices.IndexFunc(servers, func(s layaServer) bool { return s.url == addr })
	if verb == "remove" {
		if at < 0 {
			return fmt.Errorf("Agora doesn't use %s. To see the ones it does: agora laya list", addr)
		}
		servers = slices.Delete(servers, at, at+1)
	} else {
		s, err := c.connect(addr)
		if err != nil {
			return err
		}
		if at < 0 {
			servers = append(servers, s)
		} else {
			servers[at] = s
		}
	}
	if err := writeSettings(path, setLaya(content, servers)); err != nil {
		return err
	}
	if verb == "add" {
		fmt.Fprintln(c.out, "Saved.")
	} else {
		fmt.Fprintln(c.out, "Removed.")
	}
	return c.restart(path, c.out)
}

func (c layaCmd) list(servers []layaServer) error {
	if len(servers) == 0 {
		fmt.Fprintln(c.out, "Agora uses no Laya server. To add one: agora laya add ADDRESS")
		return nil
	}
	for i, s := range servers {
		state := "connected"
		if took, err := testLaya(s); err != nil {
			state = layaProblem(s, err).Error()
		} else {
			state += ", answered in " + took.String()
		}
		fmt.Fprintf(c.out, "%d. %s: %s\n", i+1, s.url, state)
	}
	return nil
}

// connect tests a server without a key, and asks for one if it wants it.
func (c layaCmd) connect(addr string) (layaServer, error) {
	s := layaServer{url: addr}
	took, err := testLaya(s)
	if errors.Is(err, system1.ErrUnauthorized) {
		fmt.Fprint(c.out, "This server needs a key. Paste it and press Return (it isn't shown): ")
		s.key, err = readHidden(c.in)
		fmt.Fprintln(c.out)
		if err != nil {
			return s, err
		}
		if !settingValue.MatchString(s.key) {
			return s, errors.New("that key is empty or has characters a key can't have (spaces, commas or quotes). Nothing was changed")
		}
		took, err = testLaya(s)
	}
	if err != nil {
		return s, fmt.Errorf("%w. Nothing was changed", layaProblem(s, err))
	}
	fmt.Fprintf(c.out, "Connected: %s answered in %s.\n", addr, took)
	return s, nil
}

// testLaya asks a server one question, as routing does.
func testLaya(s layaServer) (time.Duration, error) {
	cl := system1.NewClient(s.url, s.key, 1)
	cl.Timeout = 20 * time.Second
	start := time.Now()
	_, err := cl.Ask(context.Background(), map[string]system1.Prompt{"test": {
		State:     "Ada wrote: can you fix the build?",
		Questions: map[string]system1.Question{"request": {Type: "noul", Instructions: "Is this a request?"}},
	}})
	return max(time.Since(start).Round(time.Millisecond), time.Millisecond), err
}

func layaProblem(s layaServer, err error) error {
	switch {
	case errors.Is(err, system1.ErrUnauthorized) && s.key == "":
		return errors.New("the server needs a key")
	case errors.Is(err, system1.ErrUnauthorized):
		return errors.New("the server refused the key")
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("the server took too long to answer")
	}
	return fmt.Errorf("no usable answer from %s (%v)", s.url, err)
}

// settingValue is what can go in the settings file unquoted, for systemd and
// a shell alike, and in a comma-separated list.
var settingValue = regexp.MustCompile(`^[A-Za-z0-9._~+/=:@%\[\]-]+$`)

func layaAddress(s string) (string, error) {
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	s = strings.TrimSuffix(strings.TrimRight(s, "/"), "/predict")
	if !regexp.MustCompile(`^https?://[^/@]+`).MatchString(s) || !settingValue.MatchString(s) {
		return "", fmt.Errorf("%q isn't an address like http://192.168.1.20:8000", s)
	}
	return s, nil
}

func parseLaya(env map[string]string) []layaServer {
	keys := system1.SplitKeys(env["SYSTEM1_KEY"])
	var out []layaServer
	for i, u := range system1.SplitList(env["SYSTEM1_URL"]) {
		out = append(out, layaServer{url: u, key: system1.KeyFor(keys, i)})
	}
	return out
}

// setLaya returns the settings with these servers. Every other line stays as
// it was.
func setLaya(content string, servers []layaServer) string {
	var urls, keys []string
	keyed := false
	for _, s := range servers {
		urls, keys = append(urls, s.url), append(keys, s.key)
		keyed = keyed || s.key != ""
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(content, "\n"), "\n") {
		k, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(line), "export "), "=")
		if k = strings.TrimSpace(k); k != "SYSTEM1_URL" && k != "SYSTEM1_KEY" {
			lines = append(lines, line)
		}
	}
	if len(servers) > 0 {
		lines = append(lines, "SYSTEM1_URL="+strings.Join(urls, ","))
	}
	if keyed {
		lines = append(lines, "SYSTEM1_KEY="+strings.Join(keys, ","))
	}
	return strings.Join(lines, "\n") + "\n"
}

// writeSettings replaces the file in one step, keeping its owner and mode.
func writeSettings(path, content string) error {
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".agora-env-*") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := keepOwner(f, fi); err != nil {
		return err
	}
	if err := f.Chmod(fi.Mode().Perm()); err != nil {
		return err
	}
	if _, err := f.WriteString(content); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// readHidden reads one line, without showing it when typed in a terminal.
func readHidden(in io.Reader) (string, error) {
	if f, ok := in.(*os.File); ok {
		if fi, err := f.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
			stty := func(arg string) error {
				c := exec.Command("stty", arg)
				c.Stdin = f
				return c.Run()
			}
			if stty("-echo") == nil {
				defer func() { _ = stty("echo") }()
				stop := make(chan os.Signal, 1)
				signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
				defer signal.Stop(stop)
				go func() {
					<-stop
					_ = stty("echo")
					fmt.Fprintln(os.Stderr)
					os.Exit(1)
				}()
			}
		}
	}
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// restartAgora restarts the service the self-hosting guide sets up, or says
// that it is still to be done.
func restartAgora(path string, out io.Writer) error {
	var c, check *exec.Cmd
	switch {
	case runtime.GOOS == "linux" && path == "/etc/agora/agora.env":
		c = exec.Command("systemctl", "restart", "agora")
		check = exec.Command("systemctl", "is-active", "--quiet", "agora")
	case runtime.GOOS == "darwin":
		// setup.sh's service, or the one of the older guide.
		for _, label := range []string{"dev.kolonnade.agora", "com.example.agora"} {
			job := "gui/" + strconv.Itoa(os.Getuid()) + "/" + label
			if exec.Command("launchctl", "print", job).Run() == nil {
				c = exec.Command("launchctl", "kickstart", "-k", job)
				break
			}
		}
	}
	if c == nil {
		fmt.Fprintln(out, "Restart Agora to use the new settings.")
		return nil
	}
	fmt.Fprintln(out, "Restarting Agora…")
	if b, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("the settings are saved, but Agora didn't restart: %v %s", err, strings.TrimSpace(string(b)))
	}
	if check != nil {
		time.Sleep(3 * time.Second)
		if check.Run() != nil {
			return errors.New("the settings are saved, but Agora isn't running. See why with: sudo journalctl -u agora -n 30")
		}
	}
	fmt.Fprintln(out, "Done. Agora is using the new settings.")
	return nil
}
