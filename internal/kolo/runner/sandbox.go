package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The outer sandbox is applied by the runner around the whole CLI, on top
// of (or instead of) the CLI's own sandbox: the home folder is unreadable
// and unwritable except for the workspace, the agent's scratch directory
// and the CLI's own state; secret paths inside the workspace stay denied;
// and network traffic goes through the runner's host-filtering proxy.
//
// macOS uses Seatbelt (sandbox-exec), Linux bubblewrap (bwrap). Seatbelt
// cannot be nested: a CLI that applies its own Seatbelt sandbox fails
// inside the outer one, so under the outer sandbox the runner turns the
// CLIs' own sandboxes off and enforces writes and network itself.

// SandboxExec is macOS's Seatbelt launcher.
var SandboxExec = "/usr/bin/sandbox-exec"

// OuterSandbox reports whether the outer sandbox can run on this machine.
// It returns the mechanism ("seatbelt" or "bwrap") or an error.
func OuterSandbox(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	switch runtime.GOOS {
	case "darwin":
		if _, err := os.Stat(SandboxExec); err != nil {
			return "", fmt.Errorf("%s is missing", SandboxExec)
		}
		out, err := exec.CommandContext(ctx, SandboxExec, "-p", "(version 1)(allow default)", "/usr/bin/true").CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("sandbox-exec does not work here (already inside a sandbox?): %v %s", err, strings.TrimSpace(string(out)))
		}
		return "seatbelt", nil
	case "linux":
		bw, err := exec.LookPath("bwrap")
		if err != nil {
			return "", errors.New("bubblewrap (bwrap) is not installed; install it (apt install bubblewrap, dnf install bubblewrap)")
		}
		out, err := exec.CommandContext(ctx, bw, "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "/bin/true").CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("bwrap does not work here (user namespaces off?): %v %s", err, strings.TrimSpace(string(out)))
		}
		return "bwrap", nil
	}
	return "", fmt.Errorf("no outer sandbox for %s", runtime.GOOS)
}

// Jail is the outer sandbox for one run.
type Jail struct {
	Home string
	// RW are directories (and files) the CLI may read and write; RO it may
	// only read. They are allowed although they lie in the home folder.
	RW, RO []string
	// RWPatterns are regexes for files next to RW entries (Claude Code's
	// ~/.claude.json and its atomic-rename temp files).
	RWPatterns []string
	// ROFiles are single files the CLI may read (the login Keychain).
	ROFiles []string
	// Deny are absolute globs never readable or writable, even inside RW.
	Deny []string
	// NoWrite are absolute globs readable but never writable.
	NoWrite []string
	// Allow are absolute globs inside the workspace that Deny and NoWrite
	// do not cover (--workspace-allow).
	Allow []string
	// ReadOnly are absolute paths (files or directories) never writable,
	// whatever else allows them: a repository's .agora folder and approved
	// scripts, Homebrew's prefix under the brew preset (0022).
	ReadOnly []string
	// Checkouts are the owner's own checkouts of repositories (0116): runs
	// work in worktrees of them, so their working tree, HEAD, index, stash
	// and checked-out branch are never writable, while what a linked
	// worktree shares in .git stays writable (checkoutRules).
	Checkouts []string
	// Hide are absolute paths never readable or writable, wherever they
	// are: the broker's audit log and script copies, and the approvals
	// file (0022).
	Hide []string
	// ProxyPort, when set, limits network traffic to this machine: the CLI
	// reaches the internet only through the runner's proxy on this port.
	ProxyPort int
	// SessionSockets are more places interactive agent sessions keep their
	// cross-session messaging sockets (from SessionSocketPaths), on top of
	// the fixed ones every jail closes (0059).
	SessionSockets []string
	// UnixSockets are folders whose Unix sockets the CLI may connect to
	// while the network proxy refuses other outbound traffic: a granted
	// capability's control sockets, such as Tart's (0140).
	UnixSockets []string
	// Frozen are absolute globs never writable, except their times (a
	// granted capability's golden images: tart clone touches the source's
	// times).
	Frozen []string
}

// sessionSocketDirs are where Claude Code keeps the Unix sockets its
// interactive sessions message each other over: under $XDG_RUNTIME_DIR or
// the temporary directory, else /tmp/cc-socks-<uid>.
func sessionSocketDirs() []string {
	uid := strconv.Itoa(os.Getuid())
	return []string{"/tmp/cc-socks", "/private/tmp/cc-socks", "/tmp/cc-socks-" + uid, "/private/tmp/cc-socks-" + uid,
		"/run/user/" + uid + "/cc-socks"}
}

// SessionSocketPaths are the cross-session socket directories environ
// points at besides the fixed ones: cc-socks under $TMPDIR,
// $XDG_RUNTIME_DIR and $CLAUDE_CODE_TMPDIR, and the socket a parent Claude
// Code session named in CLAUDE_CODE_MESSAGING_SOCKET (with its directory
// when that is a cc-socks one). Each comes with the path macOS reports for
// it (/private/var for /var), which is what Seatbelt matches.
func SessionSocketPaths(environ []string) []string {
	var out []string
	add := func(p string) {
		if p == "" || !filepath.IsAbs(p) {
			return
		}
		p = filepath.Clean(p)
		for _, q := range []string{p, privateForm(p), realPath(p)} {
			if q != "" && !slices.Contains(out, q) {
				out = append(out, q)
			}
		}
	}
	for _, n := range []string{"TMPDIR", "XDG_RUNTIME_DIR", "CLAUDE_CODE_TMPDIR"} {
		if d := envValue(environ, n); d != "" {
			add(filepath.Join(d, "cc-socks"))
		}
	}
	if s := envValue(environ, "CLAUDE_CODE_MESSAGING_SOCKET"); s != "" {
		add(s)
		if strings.HasPrefix(filepath.Base(filepath.Dir(s)), "cc-socks") {
			add(filepath.Dir(s))
		}
	}
	return out
}

// privateForm is /private/x for macOS's /tmp, /var and /etc symlinks.
func privateForm(p string) string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	for _, d := range []string{"/tmp", "/var", "/etc"} {
		if p == d || strings.HasPrefix(p, d+"/") {
			return "/private" + p
		}
	}
	return ""
}

// realPath resolves symlinks in p, or in its parent when p does not exist.
func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	if r, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		return filepath.Join(r, filepath.Base(p))
	}
	return ""
}

// sessionSockets are the cross-session socket paths this jail closes.
func (j *Jail) sessionSockets() []string {
	out := sessionSocketDirs()
	for _, p := range j.SessionSockets {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// alwaysDeny are home paths denied even if a workspace or extra path would
// cover them.
var alwaysDeny = []string{".ssh", ".aws", ".gnupg", ".config/gh", ".netrc", ".git-credentials", ".docker/config.json", ".kube", ".config/kolo", "Library/Keychains"}

func sbQuote(p string) string { return strings.ReplaceAll(strings.ReplaceAll(p, `\`, `\\`), `"`, `\"`) }

// Seatbelt returns the sandbox-exec profile. Later rules win.
func (j *Jail) Seatbelt() string {
	var b strings.Builder
	w := func(s string) { b.WriteString(s + "\n") }
	w("(version 1)")
	w("(allow default)")
	home := sbQuote(j.Home)
	w(fmt.Sprintf(`(deny file-read* file-write* (subpath "%s"))`, home))
	// Path lookups (stat) still work, so the CLI can find its way to what
	// it may read; listing and reading denied directories do not.
	w(fmt.Sprintf(`(allow file-read-metadata (subpath "%s"))`, home))
	for _, p := range withCanonical(j.RO) {
		w(fmt.Sprintf(`(allow file-read* (subpath "%s"))`, sbQuote(p)))
	}
	for _, p := range withCanonical(j.RW) {
		w(fmt.Sprintf(`(allow file-read* file-write* (subpath "%s"))`, sbQuote(p)))
	}
	for _, re := range j.RWPatterns {
		w(fmt.Sprintf(`(allow file-read* file-write* (regex #"%s"))`, re))
	}
	for _, p := range alwaysDeny {
		w(fmt.Sprintf(`(deny file-read* file-write* (subpath "%s"))`, sbQuote(filepath.Join(j.Home, p))))
	}
	for _, g := range j.NoWrite {
		w(fmt.Sprintf(`(deny file-write* (regex #"%s"))`, globRegex(g)))
	}
	for _, g := range j.Frozen {
		w(fmt.Sprintf(`(deny file-write* (regex #"%s"))`, globRegex(g)))
		w(fmt.Sprintf(`(allow file-write-times (regex #"%s"))`, globRegex(g)))
	}
	for _, g := range j.Deny {
		w(fmt.Sprintf(`(deny file-read* file-write* (regex #"%s"))`, globRegex(g)))
	}
	for _, g := range j.Allow {
		w(fmt.Sprintf(`(allow file-read* file-write* (regex #"%s"))`, globRegex(g)))
	}
	for _, c := range j.Checkouts {
		frozen, shared, pinned := checkoutRules(c)
		for _, p := range withCanonical(frozen) {
			w(fmt.Sprintf(`(deny file-write* (subpath "%s"))`, sbQuote(p)))
		}
		for _, p := range withCanonical(shared) {
			w(fmt.Sprintf(`(allow file-write* (subpath "%s"))`, sbQuote(p)))
		}
		for _, p := range withCanonical(pinned) {
			w(fmt.Sprintf(`(deny file-write* (literal "%s"))`, sbQuote(p)))
		}
	}
	for _, f := range withCanonical(j.ROFiles) {
		w(fmt.Sprintf(`(allow file-read* (literal "%s"))`, sbQuote(f)))
	}
	for _, p := range withCanonical(j.ReadOnly) {
		w(fmt.Sprintf(`(deny file-write* (subpath "%s"))`, sbQuote(p)))
	}
	for _, p := range withCanonical(j.Hide) {
		w(fmt.Sprintf(`(deny file-read* file-write* (subpath "%s"))`, sbQuote(p)))
	}
	if j.ProxyPort > 0 {
		w("(deny network-outbound)")
		w(`(allow network-outbound (remote ip "localhost:*"))`)
		for _, p := range withCanonical(j.UnixSockets) {
			w(fmt.Sprintf(`(allow network-outbound (remote unix-socket (subpath "%s")))`, sbQuote(p)))
		}
	}
	// Last, so no allow above reopens them: interactive Claude Code
	// sessions' cross-session messaging sockets. A run must not be able to
	// put prompts into its person's own sessions (0059).
	for _, p := range j.sessionSockets() {
		w(fmt.Sprintf(`(deny file-read* file-write* (subpath "%s"))`, sbQuote(p)))
		w(fmt.Sprintf(`(deny network-outbound (remote unix-socket (subpath "%s")))`, sbQuote(p)))
	}
	return b.String()
}

// Bwrap returns bubblewrap arguments for the same model: the system read
// only, an empty home with the allowed paths bound back in, and denied
// files that exist at the start masked. Linux gets no network filtering:
// bwrap can only cut the network off entirely.
func (j *Jail) Bwrap(existingDenied []string) []string {
	a := []string{"--die-with-parent", "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--tmpfs", j.Home}
	for _, p := range j.RO {
		if exists(p) {
			a = append(a, "--ro-bind", p, p)
		}
	}
	for _, p := range j.RW {
		if exists(p) {
			a = append(a, "--bind", p, p)
		}
	}
	for _, f := range j.ROFiles {
		if exists(f) {
			a = append(a, "--ro-bind", f, f)
		}
	}
	// Before the masks below, which would otherwise be bound over again.
	for _, c := range j.Checkouts {
		frozen, shared, pinned := checkoutRules(c)
		if len(shared) > 0 {
			// Only a folder that exists can be bound writable: make the
			// one git would make for the first linked worktree.
			_ = os.MkdirAll(filepath.Join(c, ".git", "worktrees"), 0o755)
		}
		bind := func(flag string, ps []string) {
			for _, p := range ps {
				if exists(p) {
					a = append(a, flag, p, p)
				}
			}
		}
		bind("--ro-bind", frozen)
		bind("--bind", shared)
		bind("--ro-bind", pinned)
	}
	for _, p := range existingDenied {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			a = append(a, "--tmpfs", p)
		} else if err == nil {
			a = append(a, "--ro-bind", "/dev/null", p)
		}
	}
	for _, p := range j.ReadOnly {
		if exists(p) {
			a = append(a, "--ro-bind", p, p)
		}
	}
	for _, p := range j.Hide {
		if within(p, j.Home) && !slices.ContainsFunc(append(slices.Clone(j.RW), j.RO...), func(b string) bool { return within(p, b) }) {
			continue // the home folder is an empty tmpfs: already hidden
		}
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			a = append(a, "--tmpfs", p)
		} else if err == nil {
			a = append(a, "--ro-bind", "/dev/null", p)
		}
	}
	// Last: an empty tmpfs over each cross-session socket directory, so a
	// run cannot connect to its person's interactive sessions (0059).
	var masked []string
	for _, p := range j.sessionSockets() {
		if r := realPath(p); r != "" {
			p = r // mount on the real path, once
		}
		fi, err := os.Stat(p)
		if err != nil || slices.Contains(masked, p) {
			continue
		}
		if fi.IsDir() {
			a = append(a, "--tmpfs", p)
		} else {
			a = append(a, "--ro-bind", "/dev/null", p)
		}
		masked = append(masked, p)
	}
	return a
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// loginKeychain is the file the Security framework reads Keychain items
// from. Claude Code's sign-in and git's osxkeychain credential helper need
// it; the items stay encrypted and securityd releases each one only to the
// programs its access list names.
func loginKeychain(home string) string {
	return filepath.Join(home, "Library/Keychains/login.keychain-db")
}

// cliState are the home paths each CLI needs for its login, settings,
// sessions and caches: read and write.
func cliState(rt, home, codexHome string) (rw, ro, roFiles, patterns []string) {
	h := func(p string) string { return filepath.Join(home, p) }
	switch rt {
	case Claude:
		rw = []string{h(".claude"), h(".claude.json"), h(".local/share/claude"), h(".local/state/claude"), h(".cache/claude"),
			h("Library/Caches/claude-cli-nodejs"), h(".config/claude")}
		patterns = []string{"^" + regexp.QuoteMeta(h(".claude.json")) + `\..*$`}
	case Codex:
		rw = []string{codexHome}
	case OpenCode:
		rw = []string{h(".local/share/opencode"), h(".config/opencode"), h(".cache/opencode"), h(".local/state/opencode")}
		ro = []string{h(".opencode")}
	}
	return
}

// toolchains are home paths shell commands commonly need: Git settings,
// language toolchains and installed tools (read only), and build caches
// (read and write).
func toolchains(home string) (ro, rw []string) {
	h := func(p string) string { return filepath.Join(home, p) }
	ro = []string{h(".gitconfig"), h(".config/git"), h(".gitignore_global"), h(".local/bin"), h("go"), h(".cargo"), h(".rustup"),
		h(".nvm"), h(".bun"), h(".deno"), h(".pyenv"), h(".rbenv"), h(".volta"), h(".local/share/mise"), h(".swiftpm")}
	rw = []string{h("Library/Caches/go-build"), h("go/pkg/mod"), h(".npm"), h(".cache/pip"), h(".cache/uv"), h(".cargo/registry"),
		h("Library/Caches/org.swift.swiftpm"), h("Library/Developer/Xcode/DerivedData")}
	return ro, rw
}

// wrap puts an invocation inside the outer sandbox.
func (j *Jail) wrap(mech string, inv *Invocation) (*Invocation, error) {
	out := *inv
	switch mech {
	case "seatbelt":
		out.Bin = SandboxExec
		out.Args = append([]string{"-p", j.Seatbelt(), inv.Bin}, inv.Args...)
	case "bwrap":
		bw, err := exec.LookPath("bwrap")
		if err != nil {
			return nil, err
		}
		var denied []string
		for _, d := range j.denyRoots() {
			denied = append(denied, j.notAllowed(ScanDenied(d, j.Deny, 8, 50000, 3*time.Second))...)
		}
		args := j.Bwrap(denied)
		if inv.Dir != "" {
			args = append(args, "--chdir", inv.Dir)
		}
		out.Bin = bw
		out.Args = append(append(args, "--", inv.Bin), inv.Args...)
	default:
		return nil, fmt.Errorf("unknown outer sandbox %q", mech)
	}
	return &out, nil
}

// notAllowed drops the paths --workspace-allow covers.
func (j *Jail) notAllowed(paths []string) []string {
	if len(j.Allow) == 0 {
		return paths
	}
	m := newGlobMatcher(j.Allow)
	var out []string
	for _, p := range paths {
		if !m.Match(p) {
			out = append(out, p)
		}
	}
	return out
}

// denyRoots are the RW directories (workspace, scratch) the deny list can
// match in, for bwrap's up-front masking.
func (j *Jail) denyRoots() []string {
	var out []string
	for _, p := range j.RW {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			out = append(out, p)
		}
	}
	return out
}

// ScanDenied lists existing paths under dir that the deny globs match
// (directories once, not their contents).
func ScanDenied(dir string, deny []string, maxDepth, maxEntries int, budget time.Duration) []string {
	m := newGlobMatcher(deny)
	var out []string
	start := time.Now()
	n := 0
	base := strings.Count(filepath.Clean(dir), string(filepath.Separator))
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if n++; n > maxEntries || time.Since(start) > budget {
			return filepath.SkipAll
		}
		if m.Match(p) {
			out = append(out, p)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() && (d.Name() == "node_modules" || strings.Count(p, string(filepath.Separator))-base >= maxDepth) {
			return filepath.SkipDir
		}
		return nil
	})
	return out
}

// withCanonical adds, for each existing path, the path macOS reports for
// it when that differs (a hard-linked or symlinked dotfile): Seatbelt
// matches that one.
func withCanonical(paths []string) []string {
	out := slices.Clone(paths)
	for _, p := range paths {
		if c := canonicalPath(p); c != "" && c != p && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// checkoutRules are the outer sandbox's rules for one of the owner's
// checkouts (0116), applied in order: frozen are never writable (the
// checkout, working tree and .git alike); shared, inside .git, are
// writable again, because linked worktrees keep their objects, branches,
// reflogs and own HEAD and index there (packed-refs and its lock, for
// branch updates, only under Seatbelt); pinned, inside shared, are never
// writable: the stash, the checkout's HEAD reflog and its checked-out
// branch, whose move would change the owner's working tree under it.
// .git/config and .git/hooks stay frozen.
func checkoutRules(checkout string) (frozen, shared, pinned []string) {
	frozen = []string{checkout}
	g := filepath.Join(checkout, ".git")
	if fi, err := os.Stat(g); err != nil || !fi.IsDir() {
		return frozen, nil, nil // not a main checkout: all of it stays frozen
	}
	for _, d := range []string{"objects", "refs", "logs", "worktrees", "packed-refs", "packed-refs.lock"} {
		shared = append(shared, filepath.Join(g, d))
	}
	pinned = []string{filepath.Join(g, "refs", "stash"), filepath.Join(g, "refs", "stash.lock"),
		filepath.Join(g, "logs", "refs", "stash"), filepath.Join(g, "logs", "HEAD")}
	if b, err := os.ReadFile(filepath.Join(g, "HEAD")); err == nil {
		if ref, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "ref: "); ok && strings.HasPrefix(ref, "refs/heads/") && !strings.Contains(ref, "..") {
			pinned = append(pinned, filepath.Join(g, ref), filepath.Join(g, ref+".lock"), filepath.Join(g, "logs", ref))
		}
	}
	return frozen, shared, pinned
}
