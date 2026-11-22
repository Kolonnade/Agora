// Package gitstatus links rooms to git repositories (0034): it normalizes
// remote URLs to host/owner/repo, collects a bounded, read-only summary of
// a local checkout (branch, ahead/behind, counts, recent commits), and
// decides when kolo sends it. The server uses it to check what it stores;
// kolo uses it to collect. It never sends local paths, diffs or file
// contents.
package gitstatus

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

var (
	hostRE    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)
	segmentRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,99}$`)
	scpRE     = regexp.MustCompile(`^(?:[A-Za-z0-9._~-]+@)?([A-Za-z0-9.-]+):([^/].*)$`)
	branchRE  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/-]{0,99}$`)
)

// ErrRemote is returned for a remote that is not a recognizable
// host/owner/repo.
var ErrRemote = errors.New("a repository is a remote such as github.com/owner/repo, https://github.com/owner/repo.git or git@github.com:owner/repo.git")

// NormalizeRemote turns a git remote URL into its canonical form,
// host/owner/repo: lower-case host, no scheme, port, user, password or
// token, no trailing .git or slash. It accepts https://, http://, ssh://,
// git://, scp-like user@host:owner/repo and bare host/owner/repo. Local
// paths and file:// are refused, as are paths with fewer than two or more
// than six segments.
func NormalizeRemote(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 500 || strings.ContainsAny(s, " \t\r\n\x00\\") {
		return "", ErrRemote
	}
	var host, path string
	switch {
	case strings.Contains(s, "://"):
		u, err := url.Parse(s)
		if err != nil {
			return "", ErrRemote
		}
		switch strings.ToLower(u.Scheme) {
		case "https", "http", "ssh", "git", "git+ssh", "ssh+git":
		default:
			return "", ErrRemote
		}
		// u.User (user:token@) is dropped here: credentials never survive.
		host, path = u.Hostname(), u.Path
	case scpRE.MatchString(s) && !strings.HasPrefix(s, "/"):
		m := scpRE.FindStringSubmatch(s)
		host, path = m[1], m[2]
	default:
		if strings.HasPrefix(s, "/") || strings.HasPrefix(s, ".") || strings.HasPrefix(s, "~") {
			return "", ErrRemote
		}
		if i := strings.LastIndex(s[:max(strings.Index(s, "/"), 0)], "@"); i >= 0 {
			s = s[i+1:]
		}
		host, path, _ = strings.Cut(s, "/")
		if h, _, ok := strings.Cut(host, ":"); ok {
			host = h
		}
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if !strings.Contains(host, ".") && host != "localhost" || !hostRE.MatchString(host) {
		return "", ErrRemote
	}
	path = strings.Trim(path, "/")
	path = strings.TrimSuffix(path, ".git")
	path = strings.TrimSuffix(path, "/")
	segs := strings.Split(path, "/")
	if len(segs) < 2 || len(segs) > 6 {
		return "", ErrRemote
	}
	for _, sg := range segs {
		if !segmentRE.MatchString(sg) || sg == "." || sg == ".." || strings.Contains(sg, "..") {
			return "", ErrRemote
		}
	}
	return host + "/" + strings.Join(segs, "/"), nil
}

// WebURL is the remote's web page (https://host/owner/repo).
func WebURL(remote string) string {
	if remote == "" {
		return ""
	}
	return "https://" + remote
}

// ValidBranch reports whether b can be a room's default branch: a plain
// ref name, never an option or a range. It is used in a fixed git
// argument (refs/remotes/origin/<b>), so the check is strict.
func ValidBranch(b string) bool {
	return branchRE.MatchString(b) && !strings.Contains(b, "..") && !strings.Contains(b, "//") &&
		!strings.HasSuffix(b, "/") && !strings.HasSuffix(b, ".lock") && !strings.HasSuffix(b, ".")
}
