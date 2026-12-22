package runner

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Karyatid/cli"
)

// fakeProbe is a Raspberry Pi with git and python3, no Postgres and no
// browser; calls counts how often it was asked.
func fakeProbe(calls *atomic.Int32) *EnvProbe {
	return &EnvProbe{
		GOOS: "linux", GOARCH: "arm64",
		OSVersion: func() string { calls.Add(1); return "Debian GNU/Linux 12 (bookworm)" },
		Hardware:  func() string { return "Raspberry Pi 5 Model B Rev 1.0" },
		CPUs:      func() int { return 4 },
		MemoryMB:  func() int { return 8064 },
		LookPath: func(name string) (string, error) {
			if name == "git" || name == "python3" {
				return "/usr/bin/" + name, nil
			}
			return "", exec.ErrNotFound
		},
		Postgres: func() bool { return false },
		Browser:  func() string { return "" },
	}
}

// Every run's prompt has a "Your environment" section (0067): the runner,
// the computer, the runtime, the working directory, the sandbox, the tools,
// Postgres, a browser and the owner's notes, worked out once per worker,
// never with an environment value. The heartbeat reports the same.
func TestEnvironmentInPrompt(t *testing.T) {
	s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"ok","session_id":"s"}'`)
	var calls atomic.Int32
	s.r.EnvProbe = fakeProbe(&calls)
	s.r.Notes = "Raspberry Pi 5, 8 GB; no Postgres; OpenRouter models only"
	t.Setenv("DATABASE_PASSWORD", "hunter2-ShouldNotLeak")
	run := sampleRun()
	if fin := s.runOne(t, run); fin["status"] != "done" {
		t.Fatalf("finish %v", fin)
	}
	b, err := os.ReadFile(s.argsF)
	if err != nil {
		t.Fatal(err)
	}
	args := string(b)
	for _, want := range []string{
		"# Your environment",
		"- Runner: test (host host)",
		"- System: Debian GNU/Linux 12 (bookworm), arm64, Raspberry Pi 5 Model B Rev 1.0; 4 CPUs, 7.9 GB memory",
		"- Runtime: claude 1.0.0",
		"- Working directory: ",
		"(your private work directory)",
		"- Sandbox: none (only the CLI's own sandbox); network: open",
		"- Tools: git, python3; not found: go, node, docker, psql",
		"- Postgres: nothing answers on localhost:5432 (no local database server)",
		"- Headless browser: none found",
		"- Your owner's notes for this computer: Raspberry Pi 5, 8 GB; no Postgres; OpenRouter models only",
		"set the task to blocked (environment)",
		// The existing sections stay.
		"# Time and progress", "# Security rules",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("prompt lacks %q:\n%s", want, args)
		}
	}
	for _, leak := range []string{"agora_ShouldNotLeak000", "hunter2-ShouldNotLeak", s.home + "/.codex"} {
		if strings.Contains(args, leak) {
			t.Errorf("prompt has %q", leak)
		}
	}
	if strings.Index(args, "# Time and progress") > strings.Index(args, "# Your environment") || strings.Index(args, "# Your environment") > strings.Index(args, "# Security rules") {
		t.Errorf("sections out of order:\n%s", args)
	}

	// The heartbeat reported the same computer and the notes.
	var env map[string]any
	for _, r := range s.f.requests() {
		if r.Path == "/api/v1/runner/heartbeat" {
			env, _ = r.Body["environment"].(map[string]any)
			if r.Body["notes"] != s.r.Notes {
				t.Fatalf("heartbeat notes %v", r.Body["notes"])
			}
		}
	}
	if env == nil || env["os"] != "linux" || env["arch"] != "arm64" || env["cpus"] != float64(4) || env["memory_mb"] != float64(8064) ||
		env["sandbox"] != "none" || env["network"] != "open" || env["postgres"] != false || env["hardware"] != "Raspberry Pi 5 Model B Rev 1.0" {
		t.Fatalf("heartbeat environment %v", env)
	}
	if tools, _ := env["tools"].([]any); len(tools) != 2 || tools[0] != "git" || tools[1] != "python3" {
		t.Fatalf("tools %v", env["tools"])
	}
	// Worked out once for the worker, though it beat and ran several times.
	if n := calls.Load(); n != 1 {
		t.Fatalf("probed %d times", n)
	}
}

// The environment note describes a task's worktree, the outer sandbox's
// allow list, the tools found, Postgres and a browser.
func TestEnvironmentNoteSandboxAndWorktree(t *testing.T) {
	var calls atomic.Int32
	p := fakeProbe(&calls)
	p.GOOS, p.OSVersion, p.Hardware = "darwin", func() string { return "macOS 15.1" }, func() string { return "Mac16,10" }
	p.LookPath = func(name string) (string, error) {
		if name == "docker" {
			return "", errors.New("no")
		}
		return "/opt/homebrew/bin/" + name, nil
	}
	p.Postgres = func() bool { return true }
	p.Browser = func() string { return "Google Chrome" }
	r := &Runner{Client: client.New("https://agora.example", runnerKey), Name: "studio", Hostname: "studio", Outer: "seatbelt", EnvProbe: p, AllowHosts: []string{"pypi.org"}}
	run := sampleRun()
	run.TaskID = "abcdef0123456789"
	run.worktree = "/Users/me/.local/share/agora-runner/worktrees/x/abcdef01"
	run.ws = &Workspace{Dir: run.worktree, Shared: true}
	note := r.environmentNote(t.Context(), run, cli.Claude)
	for _, want := range []string{
		"- Runner: studio\n",
		"- System: macOS 15.1, arm64, Mac16,10",
		"- Working directory: /Users/me/.local/share/agora-runner/worktrees/x/abcdef01 (task abcdef01's worktree)",
		"- Sandbox: Seatbelt (macOS); network: localhost and these hosts only: ",
		"pypi.org",
		"- Tools: git, go, node, python3, psql; not found: docker",
		"- Postgres: something answers on localhost:5432",
		"- Headless browser: Google Chrome",
	} {
		if !strings.Contains(note, want) {
			t.Errorf("note lacks %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "owner's notes") {
		t.Errorf("notes without notes:\n%s", note)
	}
	// Full access is open.
	run.Agent.Access = AccessFull
	run.effAccess = AccessFull
	if note := r.environmentNote(t.Context(), run, cli.Claude); !strings.Contains(note, "network: open") {
		t.Errorf("full access:\n%s", note)
	}
}

func TestOSReleaseAndMemInfo(t *testing.T) {
	if got := osRelease([]byte("NAME=\"Debian\"\nPRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\n")); got != "Debian GNU/Linux 12 (bookworm)" {
		t.Errorf("os-release %q", got)
	}
	if got := memInfoMB([]byte("MemTotal:        8256560 kB\nMemFree: 1 kB\n")); got != 8063 {
		t.Errorf("meminfo %d", got)
	}
}
