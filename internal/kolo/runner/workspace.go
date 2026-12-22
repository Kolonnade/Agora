package runner

import (
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Kolonnade/Karyatid/confine"
)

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

// basenamePatterns are the "**/name" patterns, which also apply to files an
// agent puts in its outbox (a copied .env is still a .env).
func basenamePatterns(patterns []string) confine.Globs {
	var out []string
	for _, p := range patterns {
		if i := strings.LastIndex(p, "**/"); i >= 0 && !strings.Contains(p[i+3:], "/") {
			out = append(out, "/"+p[i+3:])
		}
	}
	return confine.NewGlobs(out)
}

// secretLooking flags file names that often hold secrets, for the scan.
var secretLooking = confine.NewGlobs([]string{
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
	m := confine.NewGlobs(deny)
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
