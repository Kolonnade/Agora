package runner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// DefaultWorkspaceDeny are paths inside a workspace that agents may never
// read, write or upload. Patterns without a leading / or ~ are relative to
// each workspace; ** matches any number of directories. Matching ignores
// case (macOS file systems do).
var DefaultWorkspaceDeny = []string{
	"**/.env*", "**/*.pem", "**/*.key", "**/*.p12", "**/*.pfx", "**/*.keystore", "**/*.jks",
	"**/id_rsa*", "**/id_ed25519*", "**/id_ecdsa*", "**/id_dsa*",
	"**/.aws/**", "**/.ssh/**", "**/.gnupg/**",
	"**/credentials", "**/secrets", "**/Secrets*.md",
}

// secretDataExts are the data-file extensions for credentials* and
// secrets* files (credentials.json, secrets.yaml), so that source code
// such as credentials.rs or secrets.go stays readable.
var secretDataExts = []string{"json", "yaml", "yml", "toml", "env", "txt", "csv", "xml", "ini", "conf", "cfg", "plist", "md", "properties"}

func init() {
	for _, e := range secretDataExts {
		DefaultWorkspaceDeny = append(DefaultWorkspaceDeny, "**/credentials*."+e, "**/secrets*."+e)
	}
}

// writeProtected are paths inside a workspace an agent may read but never
// write: files that run code later, outside the sandbox, when the owner
// uses git, an editor, direnv or a coding CLI in that repository.
var writeProtected = []string{
	"**/.git/hooks/**", "**/.git/config", "**/.envrc", "**/.vscode/**", "**/.idea/**",
	"**/.claude/**", "**/.mcp.json", "**/.codex/**", "**/.opencode/**", "**/opencode.json",
	"**/.husky/**", "**/.pre-commit-config.yaml", "**/.gitmodules",
	// The broker's repository scripts (0022) and a session's actions (0035):
	// scripts are approved by hash, and actions run in a person's own
	// session when called from a room; agents can change neither.
	"**/.agora", "**/.agora/**",
}

// Workspace is where an agent's CLI works: a directory of the owner's
// repositories, or by default the agent's private work directory.
type Workspace struct {
	// Dir is the CLI's working directory.
	Dir string
	// Shared is true when Dir is the owner's own directory (--workspace),
	// not the agent's private one.
	Shared bool
	// Scratch is the agent's private directory (per agent and room); the
	// outbox is inside it.
	Scratch string
	Outbox  string
	// Deny are absolute glob patterns (from DefaultWorkspaceDeny and
	// --workspace-deny) that are never readable or writable.
	Deny []string
	// Allow are absolute glob patterns (from --workspace-allow) inside the
	// workspace that Deny does not cover in the outer sandbox.
	Allow []string
}

// ExpandHome turns a leading ~ into home.
func ExpandHome(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

// CheckWorkspace validates a --workspace directory and returns its clean
// absolute path (symlinks resolved, as the sandbox sees it).
func CheckWorkspace(dir, home string) (string, error) {
	d := ExpandHome(strings.TrimSpace(dir), home)
	if d == "" {
		return "", errors.New("the workspace is empty")
	}
	abs, err := filepath.Abs(d)
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		abs = r
	}
	fi, err := os.Stat(abs)
	if err != nil || !fi.IsDir() {
		return "", fmt.Errorf("workspace %s is not a directory", abs)
	}
	h := home
	if r, err := filepath.EvalSymlinks(home); err == nil {
		h = r
	}
	if abs == "/" || abs == h || (h != "" && strings.HasPrefix(h, abs+string(filepath.Separator))) {
		return "", fmt.Errorf("workspace %s would expose your whole home folder; pick a directory inside it, such as ~/Developer", abs)
	}
	return abs, nil
}

// DenyPatterns makes the deny list absolute for a workspace: relative
// patterns are anchored at the workspace, ~ is expanded.
func DenyPatterns(workspace, home string, patterns []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		switch {
		case strings.HasPrefix(p, "~"):
			p = ExpandHome(p, home)
		case strings.HasPrefix(p, "/"):
		default:
			p = strings.TrimSuffix(workspace, "/") + "/" + strings.TrimPrefix(p, "./")
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// CheckWorkspaceAllow vets a --workspace-allow glob: relative to the
// workspace (no / or ~, no ..), and narrower than everything.
func CheckWorkspaceAllow(g string) error {
	g = strings.TrimPrefix(strings.TrimSpace(g), "./")
	switch {
	case g == "":
		return errors.New("empty glob")
	case strings.HasPrefix(g, "/") || strings.HasPrefix(g, "~"):
		return fmt.Errorf("%q: allow globs are relative to the workspace", g)
	case strings.Contains("/"+g+"/", "/../"):
		return fmt.Errorf("%q: allow globs stay inside the workspace", g)
	case strings.Trim(g, "*/") == "":
		return fmt.Errorf("%q would allow everything; name the folders, e.g. **/.venv/**", g)
	}
	return nil
}

// globRegex translates an absolute glob into a POSIX extended regex that
// matches the path and everything under it, ignoring case. ** matches any
// number of directories, * anything but /, ? one character.
func globRegex(glob string) string {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		switch {
		case c == '*' && i+1 < len(glob) && glob[i+1] == '*':
			i++
			if i+1 < len(glob) && glob[i+1] == '/' {
				i++
				b.WriteString("(.*/)?")
			} else {
				b.WriteString(".*")
			}
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			l, u := strings.ToLower(string(c)), strings.ToUpper(string(c))
			b.WriteString("[" + l + u + "]")
		case strings.ContainsRune(`\.+()|[]{}^$`, rune(c)):
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteString("(/.*)?$")
	return b.String()
}

// globMatcher compiles globs for matching in Go (uploads, the scan).
type globMatcher []*regexp.Regexp

func newGlobMatcher(globs []string) globMatcher {
	var m globMatcher
	for _, g := range globs {
		if re, err := regexp.Compile(globRegex(g)); err == nil {
			m = append(m, re)
		}
	}
	return m
}

func (m globMatcher) Match(path string) bool {
	for _, re := range m {
		if re.MatchString(path) {
			return true
		}
	}
	return false
}

// basenamePatterns are the "**/name" patterns, which also apply to files an
// agent puts in its outbox (a copied .env is still a .env).
func basenamePatterns(patterns []string) globMatcher {
	var out []string
	for _, p := range patterns {
		if i := strings.LastIndex(p, "**/"); i >= 0 && !strings.Contains(p[i+3:], "/") {
			out = append(out, "/"+p[i+3:])
		}
	}
	return newGlobMatcher(out)
}

// secretLooking flags file names that often hold secrets, for the scan.
var secretLooking = newGlobMatcher([]string{
	"/.env*", "/*.pem", "/*.p12", "/*.pfx", "/*.key", "/*.keystore", "/*.jks", "/id_rsa*", "/id_ed25519*", "/id_ecdsa*",
	"/credentials", "/credentials*.json", "/credentials*.yaml", "/credentials*.yml", "/credentials*.toml", "/credentials*.csv",
	"/*secret*.json", "/*secret*.yaml", "/*secret*.yml", "/*secret*.toml", "/*secret*.env", "/*secret*.txt", "/*secret*.md", "/secrets", "/.netrc", "/.npmrc", "/.pypirc", "/*.kdbx", "/service-account*.json", "/.git-credentials",
})

// ScanResult is what ScanWorkspace found.
type ScanResult struct {
	Denied    []string // secret-looking files the deny list covers
	Uncovered []string // secret-looking files it does not
	Truncated bool     // the scan stopped at its limits
}

// ScanWorkspace looks for secret-looking files in a workspace, bounded by
// depth, entry count and time. It never reads file contents.
func ScanWorkspace(dir string, deny []string, maxDepth, maxEntries int, budget time.Duration) ScanResult {
	var res ScanResult
	m := newGlobMatcher(deny)
	start := time.Now()
	n := 0
	base := strings.Count(filepath.Clean(dir), string(filepath.Separator))
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		n++
		if n > maxEntries || time.Since(start) > budget {
			res.Truncated = true
			return filepath.SkipAll
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", ".git", "vendor", ".build", "DerivedData", "Pods", "target", "dist", ".venv", "venv", "__pycache__":
				return filepath.SkipDir
			}
			if strings.Count(p, string(filepath.Separator))-base >= maxDepth {
				return filepath.SkipDir
			}
			if m.Match(p) {
				if secretLooking.Match("/" + d.Name()) {
					res.Denied = append(res.Denied, p)
				}
				return filepath.SkipDir
			}
			return nil
		}
		if !secretLooking.Match("/" + d.Name()) {
			return nil
		}
		if m.Match(p) {
			res.Denied = append(res.Denied, p)
		} else {
			res.Uncovered = append(res.Uncovered, p)
		}
		return nil
	})
	sort.Strings(res.Denied)
	sort.Strings(res.Uncovered)
	return res
}
