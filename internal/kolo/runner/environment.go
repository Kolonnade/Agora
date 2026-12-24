package runner

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Karyatid/detect"
)

// What the computer is like (0067). Each worker works out once what an
// agent should know about the computer it runs on (OS, CPUs and memory,
// the dev tools it has, whether Postgres and a headless browser are there)
// and caches it. The runner reports it with its heartbeat, and every run's
// prompt gets a short "Your environment" section with it, the run's own
// runtime, working directory and sandbox, and the owner's notes for this
// runner (kolo config set --runner-notes). Nothing in it comes from
// environment variables, and nothing secret is read.

// Environment is what a runner reports about its computer, as Agora stores
// it (store.RunnerEnvironment).
type Environment struct {
	OS        string   `json:"os"`
	OSVersion string   `json:"os_version,omitempty"`
	Arch      string   `json:"arch"`
	Hardware  string   `json:"hardware,omitempty"`
	CPUs      int      `json:"cpus"`
	MemoryMB  int      `json:"memory_mb"`
	Sandbox   string   `json:"sandbox"`
	Network   string   `json:"network"`
	Tools     []string `json:"tools"`
	Postgres  bool     `json:"postgres"`
	Browser   string   `json:"browser,omitempty"`
}

// EnvTools are the tools the environment says are there or not.
var EnvTools = []string{"git", "go", "node", "python3", "docker", "psql"}

// MaxNotes is the longest the owner's notes for a runner may be, in
// characters.
const MaxNotes = 500

// EnvProbe works out the environment; each field may be replaced in tests.
// A nil func uses the real probe.
type EnvProbe struct {
	// OSVersion is e.g. "macOS 15.1" or "Debian GNU/Linux 12 (bookworm)".
	OSVersion func() string
	// Hardware is the model, e.g. "Mac16,10" or "Raspberry Pi 5 Model B".
	Hardware func() string
	// MemoryMB is the physical memory.
	MemoryMB func() int
	// CPUs is the number of logical CPUs.
	CPUs func() int
	// LookPath finds a tool, as exec.LookPath does.
	LookPath func(name string) (string, error)
	// Postgres reports whether something answers on localhost:5432.
	Postgres func() bool
	// Browser is the name of a browser that can run headless, or "".
	Browser func() string
	// GOOS and GOARCH default to the running build's.
	GOOS, GOARCH string
}

// probeEnvironment works out the environment with p's probes, for a runner
// whose outer sandbox is outer ("seatbelt", "bwrap" or "").
func probeEnvironment(p *EnvProbe, outer, home string) Environment {
	if p == nil {
		p = &EnvProbe{}
	}
	goos, arch := p.GOOS, p.GOARCH
	if goos == "" {
		goos = runtime.GOOS
	}
	if arch == "" {
		arch = runtime.GOARCH
	}
	e := Environment{OS: goos, Arch: arch, Sandbox: orStr(outer, "none"), Network: "open", Tools: []string{}}
	if outer == "seatbelt" {
		e.Network = "allow-list"
	}
	or := func(f func() string, def func() string) string {
		if f != nil {
			return f()
		}
		return def()
	}
	e.OSVersion = strings.TrimSpace(or(p.OSVersion, func() string { return osVersion(goos) }))
	e.Hardware = strings.TrimSpace(or(p.Hardware, func() string { return hardwareModel(goos) }))
	if p.CPUs != nil {
		e.CPUs = p.CPUs()
	} else {
		e.CPUs = runtime.NumCPU()
	}
	if p.MemoryMB != nil {
		e.MemoryMB = p.MemoryMB()
	} else {
		e.MemoryMB = memoryMB(goos)
	}
	look := p.LookPath
	if look == nil {
		look = func(name string) (string, error) { return lookTool(name, home) }
	}
	for _, t := range EnvTools {
		if _, err := look(t); err == nil {
			e.Tools = append(e.Tools, t)
		}
	}
	if p.Postgres != nil {
		e.Postgres = p.Postgres()
	} else {
		e.Postgres = dialPostgres(300 * time.Millisecond)
	}
	e.Browser = strings.TrimSpace(or(p.Browser, func() string { return findBrowser(goos, home, look) }))
	return e
}

// lookTool finds a tool on PATH, else in the folders installers use.
func lookTool(name, home string) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	for _, d := range append(detect.InstallDirs(home), "/usr/local/go/bin", "/usr/bin") {
		p := filepath.Join(d, name)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", exec.ErrNotFound
}

// dialPostgres reports whether something accepts a TCP connection on
// localhost:5432 within timeout.
func dialPostgres(timeout time.Duration) bool {
	c, err := net.DialTimeout("tcp", "localhost:5432", timeout)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// findBrowser names a browser that can run headless: Chrome, Chromium,
// Edge or Firefox on PATH or in /Applications, or one Playwright installed.
func findBrowser(goos, home string, look func(string) (string, error)) string {
	for _, n := range []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "chrome", "chrome-headless-shell", "microsoft-edge", "firefox"} {
		if _, err := look(n); err == nil {
			return n
		}
	}
	if goos == "darwin" {
		for _, app := range []string{"Google Chrome", "Chromium", "Microsoft Edge", "Firefox"} {
			if _, err := os.Stat(filepath.Join("/Applications", app+".app")); err == nil {
				return app
			}
		}
	}
	if home != "" {
		cache := filepath.Join(home, ".cache", "ms-playwright")
		if goos == "darwin" {
			cache = filepath.Join(home, "Library", "Caches", "ms-playwright")
		}
		if ds, err := os.ReadDir(cache); err == nil {
			for _, d := range ds {
				if strings.HasPrefix(d.Name(), "chromium") || strings.HasPrefix(d.Name(), "firefox") {
					return "Playwright " + strings.SplitN(d.Name(), "-", 2)[0]
				}
			}
		}
	}
	return ""
}

// probeCmd runs a short command and returns its trimmed output, or "".
func probeCmd(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func osVersion(goos string) string {
	switch goos {
	case "darwin":
		if v := probeCmd("/usr/bin/sw_vers", "-productVersion"); v != "" {
			return "macOS " + v
		}
		return "macOS"
	case "linux":
		if b, err := os.ReadFile("/etc/os-release"); err == nil {
			if v := osRelease(b); v != "" {
				return v
			}
		}
		return "Linux"
	}
	return goos
}

// osRelease is PRETTY_NAME from an os-release file.
func osRelease(b []byte) string {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "PRETTY_NAME="); ok {
			return strings.Trim(v, `"'`)
		}
	}
	return ""
}

func hardwareModel(goos string) string {
	switch goos {
	case "darwin":
		return probeCmd("/usr/sbin/sysctl", "-n", "hw.model")
	case "linux":
		if b, err := os.ReadFile("/proc/device-tree/model"); err == nil {
			return strings.TrimRight(string(b), "\x00\n ")
		}
	}
	return ""
}

func memoryMB(goos string) int {
	switch goos {
	case "darwin":
		if n, err := strconv.ParseInt(probeCmd("/usr/sbin/sysctl", "-n", "hw.memsize"), 10, 64); err == nil {
			return int(n >> 20)
		}
	case "linux":
		if b, err := os.ReadFile("/proc/meminfo"); err == nil {
			return memInfoMB(b)
		}
	}
	return 0
}

// memInfoMB is MemTotal from /proc/meminfo, in MB.
func memInfoMB(b []byte) int {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "MemTotal:"); ok {
			f := strings.Fields(v)
			if len(f) > 0 {
				if kb, err := strconv.Atoi(f[0]); err == nil {
					return kb >> 10
				}
			}
		}
	}
	return 0
}

// environment returns this worker's environment, worked out once.
func (r *Runner) environment() Environment {
	r.envOnce.Do(func() {
		home := r.Home
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		r.env = probeEnvironment(r.EnvProbe, r.Outer, home)
	})
	return r.env
}

// sandboxWords names the outer sandbox.
func sandboxWords(outer string) string {
	switch outer {
	case "seatbelt":
		return "Seatbelt (macOS)"
	case "bwrap":
		return "bubblewrap (Linux)"
	}
	return "none (only the CLI's own sandbox)"
}

// memoryWords is memory in MB as "8 GB" or "512 MB".
func memoryWords(mb int) string {
	if mb >= 1024 {
		gb := float64(mb) / 1024
		if gb >= 10 || gb == float64(int(gb)) {
			return fmt.Sprintf("%.0f GB", gb)
		}
		return fmt.Sprintf("%.1f GB", gb)
	}
	return fmt.Sprintf("%d MB", mb)
}

// environmentNote is the "Your environment" section of a run's prompt.
func (r *Runner) environmentNote(ctx context.Context, run *Run, rt string) string {
	e := r.environment()
	var b strings.Builder
	b.WriteString("# Your environment\n")
	b.WriteString("This run is on your owner's computer. What it has (worked out when the runner started; check before relying on anything not listed):\n")
	name := orStr(r.Name, r.Hostname)
	fmt.Fprintf(&b, "- Runner: %s", name)
	if r.Hostname != "" && r.Hostname != name {
		fmt.Fprintf(&b, " (host %s)", r.Hostname)
	}
	b.WriteString("\n")
	sys := orStr(e.OSVersion, e.OS)
	fmt.Fprintf(&b, "- System: %s, %s", sys, e.Arch)
	if e.Hardware != "" {
		fmt.Fprintf(&b, ", %s", e.Hardware)
	}
	if e.CPUs > 0 {
		fmt.Fprintf(&b, "; %d CPUs", e.CPUs)
	}
	if e.MemoryMB > 0 {
		fmt.Fprintf(&b, ", %s memory", memoryWords(e.MemoryMB))
	}
	b.WriteString("\n")
	ver := ""
	if r.Detector != nil {
		ver = r.Detector.Get(ctx)[rt].Version
	}
	fmt.Fprintf(&b, "- Runtime: %s", rt)
	if ver != "" {
		fmt.Fprintf(&b, " %s", ver)
	}
	if run.Agent.Model != "" {
		fmt.Fprintf(&b, ", model %s", run.Agent.Model)
	}
	b.WriteString("\n")
	if ws := run.ws; ws != nil {
		where := "your private work directory"
		switch {
		case run.worktree != "":
			where = "the task's worktree"
			if run.TaskID != "" {
				where = "task " + shortTask(run.TaskID) + "'s worktree"
			}
		case ws.Shared:
			where = "your owner's workspace"
		}
		fmt.Fprintf(&b, "- Working directory: %s (%s)", ws.Dir, where)
		if run.wtNote != "" {
			b.WriteString("; no task worktree here")
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "- Sandbox: %s; network: %s\n", sandboxWords(r.Outer), r.networkWords(run, rt))
	var have, lack []string
	for _, t := range EnvTools {
		if contains(e.Tools, t) {
			have = append(have, t)
		} else {
			lack = append(lack, t)
		}
	}
	b.WriteString("- Tools:")
	if len(have) > 0 {
		b.WriteString(" " + strings.Join(have, ", "))
	} else {
		b.WriteString(" none of the usual ones")
	}
	if len(lack) > 0 {
		b.WriteString("; not found: " + strings.Join(lack, ", "))
	}
	b.WriteString("\n")
	b.WriteString(r.capabilityNote(run))
	if run.pgClosed {
		b.WriteString("- Postgres: the server on localhost:5432 is closed to you, because it asks nobody for a password. " +
			"If a task needs a database, don't look for a way around this: say so, and that `kolo doctor` tells your owner how to fix it\n")
	} else if e.Postgres {
		b.WriteString("- Postgres: something answers on localhost:5432\n")
	} else {
		b.WriteString("- Postgres: nothing answers on localhost:5432 (no local database server)\n")
	}
	if e.Browser != "" {
		fmt.Fprintf(&b, "- Headless browser: %s\n", e.Browser)
	} else {
		b.WriteString("- Headless browser: none found\n")
	}
	if n := strings.TrimSpace(r.Notes); n != "" {
		fmt.Fprintf(&b, "- Your owner's notes for this computer: %s\n", oneLine(n))
	}
	b.WriteString("If the work needs something this computer lacks, don't work around it: say what is missing and set the task to blocked (environment).")
	return b.String()
}

// networkWords says what a run may reach over the network.
func (r *Runner) networkWords(run *Run, rt string) string {
	if r.Outer == "" {
		return "open"
	}
	if r.Outer == "bwrap" {
		return "open (bubblewrap does not filter the network)"
	}
	hosts := r.netHosts(run, rt)
	if contains(hosts, "*") {
		return "open"
	}
	// The owner's own allowed hosts first: the provider's and git's are
	// the same everywhere.
	var hs []string
	for _, h := range append(slices.Clone(r.AllowHosts), hosts...) {
		if !contains(hs, h) {
			hs = append(hs, h)
		}
	}
	const show = 12
	more := ""
	if len(hs) > show {
		more = fmt.Sprintf(" and %d more", len(hs)-show)
		hs = hs[:show]
	}
	return "localhost and these hosts only: " + strings.Join(hs, ", ") + more
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}
