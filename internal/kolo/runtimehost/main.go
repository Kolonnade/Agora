package runtimehost

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

// Help is `kolo runtime-host`'s usage.
const Help = `usage: kolo runtime-host --socket PATH

The process that owns one live agent runtime (0173): a Claude Code, Codex
or OpenCode process and its session, for one agent, room and scope.
kolo runner starts it (with --live-runtimes) and controls it over the
Unix socket PATH, which must be in a folder only you can open; the
runner sends what the runtime is started with and each turn, and the
host streams the runtime's events back. Its stdout is a readable,
redacted view of the session (the runner keeps it in the socket's folder
as <key>.log).

With Belfry (0179) the runner starts it in a Belfry terminal of its own,
so its view is the terminal's output, which the owner can watch; typed
input is ignored.

It stops the runtime at its turn boundary and exits when the runner
disconnects, or on SIGTERM or SIGHUP (a person closing its terminal: a
running turn is interrupted at once, since Belfry ends the process two
seconds later); the session is saved and the next process resumes it.
You don't run it yourself.`

// Main runs the host; it returns the exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("runtime-host", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sock := fs.String("socket", "", "the control socket's path")
	fs.Usage = func() { fmt.Fprintln(stderr, Help) }
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *sock == "" {
		fmt.Fprintln(stderr, Help)
		return 2
	}
	return Run(*sock, stdout, stderr)
}

// Run serves the host on the socket path sock; it returns the exit code.
func Run(sock string, stdout, stderr io.Writer) int {
	if fi, err := os.Stat(dirOf(sock)); err != nil || fi.Mode().Perm()&0o077 != 0 {
		fmt.Fprintf(stderr, "kolo runtime-host: the socket's folder must exist and be open only to you (mode 0700)\n")
		return 2
	}
	ln, err := listen(sock)
	if err != nil {
		fmt.Fprintf(stderr, "kolo runtime-host: %v\n", err)
		return 1
	}
	defer os.Remove(sock)
	defer ln.Close()
	h := &Host{Out: stdout}
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
	go func() {
		s := <-sig
		h.Signalled(s == syscall.SIGHUP, s.String())
		ln.Close()
	}()
	if err := h.Serve(ln); err != nil {
		fmt.Fprintf(stderr, "kolo runtime-host: %v\n", err)
		return 1
	}
	return 0
}

func dirOf(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			if i == 0 {
				return "/"
			}
			return p[:i]
		}
	}
	return "."
}
