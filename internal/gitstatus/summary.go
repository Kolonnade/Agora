package gitstatus

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits on what a summary carries. The server clamps to the same limits,
// so a client cannot store more than this.
const (
	MaxFiles     = 50
	MaxCommits   = 20
	MaxWorktrees = 20
	// DefaultCommits is how many recent commits a summary lists unless
	// configured otherwise.
	DefaultCommits = 10
	maxText        = 200
	maxPath        = 300
)

// Summary is what kolo sends about one checkout: never a local path, a
// diff or a file's contents.
type Summary struct {
	// Remote is the checkout's remote, normalized (host/owner/repo).
	Remote string `json:"remote"`
	// Unavailable is set (with a short reason) when the status could not be
	// collected in time; the rest is then empty.
	Unavailable string `json:"unavailable,omitempty"`
	Branch      string `json:"branch,omitempty"`
	Detached    bool   `json:"detached,omitempty"`
	Head        string `json:"head,omitempty"`
	Upstream    string `json:"upstream,omitempty"`
	Ahead       int    `json:"ahead"`
	Behind      int    `json:"behind"`
	// DefaultBranch is the room's default branch, and AheadOfDefault and
	// BehindDefault count commits against origin/<default> (-1: unknown).
	DefaultBranch  string `json:"default_branch,omitempty"`
	AheadOfDefault int    `json:"ahead_of_default"`
	BehindDefault  int    `json:"behind_default"`
	Staged         int    `json:"staged"`
	Modified       int    `json:"modified"`
	Untracked      int    `json:"untracked"`
	Conflicted     int    `json:"conflicted"`
	Stashes        int    `json:"stashes"`
	// Files are changed file names (relative to the checkout), at most
	// MaxFiles, without those on the deny list. FilesOmitted counts the
	// rest, Denied those left out for the deny list.
	Files        []File     `json:"files"`
	FilesOmitted int        `json:"files_omitted,omitempty"`
	Denied       int        `json:"denied,omitempty"`
	Worktrees    []Worktree `json:"worktrees"`
	Commits      []Commit   `json:"commits"`
}

// File is one changed file: its path in the repository and its state
// (staged, modified, untracked, conflicted).
type File struct {
	Path  string `json:"path"`
	State string `json:"state"`
}

// Worktree is one of the checkout's worktrees: its branch and HEAD, never
// its path.
type Worktree struct {
	Branch   string `json:"branch,omitempty"`
	Head     string `json:"head,omitempty"`
	Detached bool   `json:"detached,omitempty"`
	Main     bool   `json:"main,omitempty"`
}

// Commit is one recent commit.
type Commit struct {
	Hash    string    `json:"hash"`
	Subject string    `json:"subject"`
	Author  string    `json:"author"`
	Time    time.Time `json:"time"`
}

// Clean reports whether the checkout has nothing uncommitted.
func (s *Summary) Clean() bool {
	return s.Staged == 0 && s.Modified == 0 && s.Untracked == 0 && s.Conflicted == 0
}

// Unpushed reports whether the checkout has commits its upstream lacks,
// or a branch with no upstream at all.
func (s *Summary) Unpushed() bool {
	return s.Unavailable == "" && !s.Detached && s.Branch != "" && (s.Ahead > 0 || s.Upstream == "")
}

// Clamp bounds every field: counts are non-negative, lists and strings are
// cut to the limits, and text is made valid one-line UTF-8.
func (s *Summary) Clamp() {
	s.Remote = text(s.Remote, maxText)
	s.Unavailable = text(s.Unavailable, maxText)
	s.Branch = text(s.Branch, maxText)
	s.Head = hexish(s.Head)
	s.Upstream = text(s.Upstream, maxText)
	s.DefaultBranch = text(s.DefaultBranch, maxText)
	for _, p := range []*int{&s.Ahead, &s.Behind, &s.Staged, &s.Modified, &s.Untracked, &s.Conflicted, &s.Stashes, &s.FilesOmitted, &s.Denied} {
		*p = min(max(*p, 0), 1_000_000)
	}
	for _, p := range []*int{&s.AheadOfDefault, &s.BehindDefault} {
		*p = min(max(*p, -1), 1_000_000)
	}
	if len(s.Files) > MaxFiles {
		s.FilesOmitted += len(s.Files) - MaxFiles
		s.Files = s.Files[:MaxFiles]
	}
	for i := range s.Files {
		s.Files[i].Path = text(s.Files[i].Path, maxPath)
		switch s.Files[i].State {
		case "staged", "modified", "untracked", "conflicted":
		default:
			s.Files[i].State = "modified"
		}
	}
	if len(s.Worktrees) > MaxWorktrees {
		s.Worktrees = s.Worktrees[:MaxWorktrees]
	}
	for i := range s.Worktrees {
		s.Worktrees[i].Branch = text(s.Worktrees[i].Branch, maxText)
		s.Worktrees[i].Head = hexish(s.Worktrees[i].Head)
	}
	if len(s.Commits) > MaxCommits {
		s.Commits = s.Commits[:MaxCommits]
	}
	for i := range s.Commits {
		s.Commits[i].Hash = hexish(s.Commits[i].Hash)
		s.Commits[i].Subject = text(s.Commits[i].Subject, maxText)
		s.Commits[i].Author = text(s.Commits[i].Author, 80)
		s.Commits[i].Time = s.Commits[i].Time.UTC().Truncate(time.Second)
	}
	if s.Files == nil {
		s.Files = []File{}
	}
	if s.Worktrees == nil {
		s.Worktrees = []Worktree{}
	}
	if s.Commits == nil {
		s.Commits = []Commit{}
	}
}

// Hash is a digest of the summary, to tell whether it changed since the
// last report.
func (s *Summary) Hash() string {
	b, _ := json.Marshal(s)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:16])
}

func text(s string, n int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "?")
	}
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' || r == '\t' || r < 0x20 }), " ")
	s = strings.TrimSpace(s)
	if len(s) > n {
		cut := n
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	return s
}

// hexish keeps a commit hash: hex digits only, at most 64.
func hexish(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) > 64 {
		s = s[:64]
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return ""
		}
	}
	return s
}
