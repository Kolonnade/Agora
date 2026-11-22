package runner

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Repository scripts (0022): a repository lists scripts in
// .agora/config.json; once the machine's owner has approved them with
// `kolo broker allow` (which records the SHA-256 of the config and of
// every script, in kolo's own configuration directory, which the sandbox
// closes), agents can run them through the broker.
//
// The file in the workspace grants nothing by itself. A config can arrive
// from a pull, a branch or a commit an agent builds with git plumbing, so
// "committed in git" proves nothing about who wrote it, and every process
// runs as the same OS user, so file ownership doesn't either. What counts
// is the owner's approval of these exact bytes: if the config or any
// listed script changes, its scripts stop working until the owner approves
// them again. The broker reads a script, checks its hash and runs a
// private copy of those bytes, so the script can't be swapped between the
// check and the run.

// RepoConfigPath is where a repository lists its scripts.
const RepoConfigPath = ".agora/config.json"

const (
	maxRepoConfig = 64 << 10
	maxRepoScript = 1 << 20
)

// RepoConfig is .agora/config.json.
type RepoConfig struct {
	Scripts map[string]RepoScript `json:"scripts"`
}

// RepoScript is one script a repository offers.
type RepoScript struct {
	// Run is the script's path, relative to the repository.
	Run         string    `json:"run"`
	Description string    `json:"description,omitempty"`
	Args        []RepoArg `json:"args,omitempty"`
	// Agents are the handles that may run it (default: all the owner's).
	Agents  []string          `json:"agents,omitempty"`
	Timeout string            `json:"timeout,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Mode    string            `json:"mode,omitempty"`
}

// RepoArg is a fixed argument ("staging") or one the agent gives
// ({"name": "service", "pattern": "^[a-z-]+$"}).
type RepoArg struct {
	Literal string
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
}

func (a *RepoArg) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &a.Literal)
	}
	var v struct {
		Name    string `json:"name"`
		Pattern string `json:"pattern"`
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil {
		return err
	}
	if v.Name == "" || v.Pattern == "" {
		return errors.New(`an argument is a string, or {"name": ..., "pattern": ...}`)
	}
	a.Name, a.Pattern = v.Name, v.Pattern
	return nil
}

// RepoSnapshot is a repository's config and scripts as read now.
type RepoSnapshot struct {
	Root   string
	Config RepoConfig
	// ConfigHash and Scripts (path → hash) are SHA-256, hex.
	ConfigHash string
	Scripts    map[string]string
	// bodies are the scripts' bytes, by path.
	bodies map[string][]byte
}

// ReadRepo reads a repository's .agora/config.json and the scripts it
// lists, refusing symlinks anywhere on the way (in the repository),
// non-regular files, paths outside the repository, and oversized files.
// root must be the repository's real path (no symlinks).
func ReadRepo(root string) (*RepoSnapshot, error) {
	if real, err := filepath.EvalSymlinks(root); err != nil {
		return nil, err
	} else if real != filepath.Clean(root) {
		return nil, fmt.Errorf("%s is reached through a symlink (%s)", root, real)
	}
	rt, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer rt.Close()
	cfgBytes, err := readNoLinks(rt, RepoConfigPath, maxRepoConfig)
	if err != nil {
		return nil, err
	}
	snap := &RepoSnapshot{Root: root, ConfigHash: sha(cfgBytes), Scripts: map[string]string{}, bodies: map[string][]byte{}}
	d := json.NewDecoder(bytes.NewReader(cfgBytes))
	d.DisallowUnknownFields()
	if err := d.Decode(&snap.Config); err != nil {
		return nil, fmt.Errorf("%s: %v", RepoConfigPath, err)
	}
	if len(snap.Config.Scripts) == 0 {
		return nil, fmt.Errorf("%s lists no scripts", RepoConfigPath)
	}
	for name, sc := range snap.Config.Scripts {
		if _, err := sc.compile(name, root); err != nil {
			return nil, err
		}
		p := filepath.Clean(sc.Run)
		if _, ok := snap.bodies[p]; ok {
			continue
		}
		b, err := readNoLinks(rt, p, maxRepoScript)
		if err != nil {
			return nil, fmt.Errorf("script %s: %v", name, err)
		}
		snap.bodies[p], snap.Scripts[p] = b, sha(b)
	}
	return snap, nil
}

func (sc RepoScript) compile(name, root string) (*brokerTool, error) {
	fail := func(f string, a ...any) (*brokerTool, error) {
		return nil, fmt.Errorf("%s: script %s: "+f, append([]any{RepoConfigPath, name}, a...)...)
	}
	if !brokerNameRE.MatchString(name) {
		return fail("use lower-case letters, digits and _ in the name (starting with a letter)")
	}
	p := filepath.Clean(sc.Run)
	if sc.Run == "" || !filepath.IsLocal(sc.Run) || strings.ContainsRune(sc.Run, '\\') {
		return fail("run %q must be a path inside the repository", sc.Run)
	}
	if first := strings.Split(filepath.ToSlash(p), "/")[0]; first == ".git" {
		return fail("run %q is inside .git", sc.Run)
	}
	t := &brokerTool{name: name, desc: sc.Description, source: "repo", program: p, repo: root, agents: normHandles(sc.Agents)}
	var argv []string
	patterns := map[string]string{}
	for _, a := range sc.Args {
		if a.Name == "" {
			argv = append(argv, a.Literal)
			continue
		}
		if !regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`).MatchString(a.Name) {
			return fail("argument name %q: use lower-case letters, digits and _", a.Name)
		}
		if _, dup := patterns[a.Name]; dup {
			return fail("argument %s is listed twice", a.Name)
		}
		patterns[a.Name] = a.Pattern
		argv = append(argv, "{"+a.Name+"}")
	}
	if err := t.setArgs(argv, patterns); err != nil {
		return fail("%v", err)
	}
	var err error
	if t.env, err = checkBrokerEnv(sc.Env); err != nil {
		return fail("%v", err)
	}
	if name == "verify" && sc.Timeout != "" {
		// The pipeline's build check runs a whole test suite: its
		// default is 15m (DefaultVerifyTimeout), so it may name up to an
		// hour, more than other broker scripts (0056).
		if d, perr := time.ParseDuration(sc.Timeout); perr == nil && d > brokerMaxTimeout && d <= verifyMaxTimeout {
			t.timeout = d
			if err := checkMode(sc.Mode); err != nil {
				return fail("%v", err)
			}
			return t, nil
		}
	}
	if t.timeout, err = brokerTimeout(sc.Timeout); err != nil {
		return fail("%v", err)
	}
	if err := checkMode(sc.Mode); err != nil {
		return fail("%v", err)
	}
	return t, nil
}

// readNoLinks reads a regular file under rt, refusing a symlink at any
// component of rel.
func readNoLinks(rt *os.Root, rel string, max int64) ([]byte, error) {
	if !filepath.IsLocal(rel) {
		return nil, fmt.Errorf("%s is not inside the repository", rel)
	}
	parts := strings.Split(filepath.ToSlash(filepath.Clean(rel)), "/")
	for i := range parts {
		sub := filepath.Join(parts[:i+1]...)
		fi, err := rt.Lstat(sub)
		if err != nil {
			return nil, err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("%s is a symlink", sub)
		}
		if i == len(parts)-1 && !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", rel)
		}
	}
	// O_NONBLOCK: a FIFO swapped in after the check must not hang the
	// runner; the Stat below refuses it.
	f, err := rt.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", rel)
	}
	if fi.Size() > max {
		return nil, fmt.Errorf("%s is larger than %d bytes", rel, max)
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s is larger than %d bytes", rel, max)
	}
	return b, nil
}

func sha(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// riskyScriptRE are things a script can do that run code or read input an
// agent can change, which `kolo broker allow` warns about.
var riskyScriptRE = []struct {
	re   *regexp.Regexp
	what string
}{
	{regexp.MustCompile(`(?m)(^|[;&|]\s*|\s)(source|\.)\s+\S`), "sources another file"},
	{regexp.MustCompile(`\b(npm|npx|yarn|pnpm|bun|make|rake|pip|pip3|uv|poetry|cargo|go\s+run|bundle|gradle|mvn)\b`), "runs a build tool or package manager (which runs code from the repository)"},
	{regexp.MustCompile(`\beval\b`), "uses eval"},
	{regexp.MustCompile(`\.env\b`), "reads a .env file"},
	{regexp.MustCompile(`\|\s*(ba|z)?sh\b`), "pipes into a shell"},
}

// Warnings lists what in the scripts deserves a second look.
func (s *RepoSnapshot) Warnings() []string {
	var out []string
	for _, p := range slices.Sorted(maps.Keys(s.bodies)) {
		for _, r := range riskyScriptRE {
			if r.re.Match(s.bodies[p]) {
				out = append(out, fmt.Sprintf("%s %s: it runs outside the sandbox, so anything it reads or runs that an agent can edit is a way out", p, r.what))
			}
		}
	}
	return out
}

// RepoApproval is the owner's approval of a repository's scripts.
type RepoApproval struct {
	Config     string            `json:"config_sha256"`
	Scripts    map[string]string `json:"scripts"`
	ApprovedAt time.Time         `json:"approved_at"`
}

// BrokerApprovals is the approvals file.
type BrokerApprovals struct {
	Repos map[string]RepoApproval `json:"repos"`
}

// LoadApprovals reads the approvals file; a missing file has none.
func LoadApprovals(path string) (*BrokerApprovals, error) {
	a := &BrokerApprovals{Repos: map[string]RepoApproval{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, a); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	if a.Repos == nil {
		a.Repos = map[string]RepoApproval{}
	}
	return a, nil
}

// SaveApprovals writes the approvals file atomically, 0600.
func SaveApprovals(path string, a *BrokerApprovals) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".approvals-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Approve records the snapshot's hashes as approved.
func (a *BrokerApprovals) Approve(s *RepoSnapshot) {
	a.Repos[s.Root] = RepoApproval{Config: s.ConfigHash, Scripts: s.Scripts, ApprovedAt: time.Now().UTC().Truncate(time.Second)}
}

// Check compares a snapshot with the approval, naming what changed.
func (ap RepoApproval) Check(s *RepoSnapshot) error {
	var changed []string
	if ap.Config != s.ConfigHash {
		changed = append(changed, RepoConfigPath)
	}
	for p, h := range s.Scripts {
		if ap.Scripts[p] != h {
			changed = append(changed, p)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	sort.Strings(changed)
	return fmt.Errorf("%s changed since the owner approved it (%s); its scripts are off until the owner runs `kolo broker allow` there again",
		s.Root, strings.Join(changed, ", "))
}

// RepoRoot finds the repository root for dir: the nearest directory
// (dir or above) with .agora/config.json, with symlinks resolved.
func RepoRoot(dir string) (string, error) {
	d, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(d); err == nil {
		d = r
	}
	for {
		if fi, err := os.Lstat(filepath.Join(d, RepoConfigPath)); err == nil && !fi.IsDir() {
			return d, nil
		}
		up := filepath.Dir(d)
		if up == d {
			return "", fmt.Errorf("no %s in %s or above", RepoConfigPath, dir)
		}
		d = up
	}
}

// repoTools are the scripts of the approved repositories inside ws, as
// they are now; repositories that changed since approval are problems.
func repoTools(approvals, ws string) (tools []*brokerTool, problems []string) {
	a, err := LoadApprovals(approvals)
	if err != nil {
		return nil, []string{"reading the approvals: " + err.Error()}
	}
	wsReal := ws
	if r, err := filepath.EvalSymlinks(ws); err == nil {
		wsReal = r
	}
	for _, root := range slices.Sorted(maps.Keys(a.Repos)) {
		if !within(root, wsReal) {
			continue
		}
		snap, err := ReadRepo(root)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", root, err))
			continue
		}
		if err := a.Repos[root].Check(snap); err != nil {
			problems = append(problems, err.Error())
			continue
		}
		prefix, _ := filepath.Rel(wsReal, root)
		if prefix == "." {
			prefix = filepath.Base(root)
		}
		for name, sc := range snap.Config.Scripts {
			t, err := sc.compile(name, root)
			if err != nil {
				problems = append(problems, err.Error())
				continue
			}
			t.name = filepath.ToSlash(prefix) + ":" + name
			tools = append(tools, t)
		}
	}
	return tools, problems
}

// scriptCopy reads a repo script again, checks it against the approval,
// and writes those bytes to a private, executable copy under the broker's
// directory, which the sandbox hides. cleanup removes it.
func (s *brokerRun) scriptCopy(t *brokerTool) (path, hash string, cleanup func(), err error) {
	a, err := LoadApprovals(s.b.Approvals)
	if err != nil {
		return "", "", nil, err
	}
	ap, ok := a.Repos[t.repo]
	if !ok {
		return "", "", nil, fmt.Errorf("%s is no longer approved", t.repo)
	}
	snap, err := ReadRepo(t.repo)
	if err != nil {
		return "", "", nil, err
	}
	if err := ap.Check(snap); err != nil {
		return "", "", nil, err
	}
	body, ok := snap.bodies[t.program]
	if !ok {
		return "", "", nil, fmt.Errorf("%s is not listed any more", t.program)
	}
	dir := filepath.Join(s.dir, "exec")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", nil, err
	}
	tmp, err := os.MkdirTemp(dir, "run-")
	if err != nil {
		return "", "", nil, err
	}
	cleanup = func() { os.RemoveAll(tmp) }
	p := filepath.Join(tmp, filepath.Base(t.program))
	if err := os.WriteFile(p, body, 0o700); err != nil {
		cleanup()
		return "", "", nil, err
	}
	return p, snap.Scripts[t.program], cleanup, nil
}

// approvedScripts are the files of the approved repositories in ws, which
// the sandbox makes read-only (the hashes are what count; this keeps an
// agent from breaking them by accident).
func approvedScripts(approvals, ws string) []string {
	a, err := LoadApprovals(approvals)
	if err != nil {
		return nil
	}
	var out []string
	for root, ap := range a.Repos {
		if !within(root, ws) {
			continue
		}
		out = append(out, filepath.Join(root, ".agora"))
		for p := range ap.Scripts {
			out = append(out, filepath.Join(root, p))
		}
	}
	sort.Strings(out)
	return out
}
