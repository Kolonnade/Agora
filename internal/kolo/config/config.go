// Package config stores kolo's profiles. Settings live in a JSON file under
// $XDG_CONFIG_HOME/kolo (or ~/.config/kolo); API keys live in the macOS
// Keychain on darwin and in a 0600 file next to the settings elsewhere.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// DefaultProfile is used when no profile is named.
const DefaultProfile = "default"

// Profile is one Agora server and key.
type Profile struct {
	URL string `json:"url,omitempty"`
	// Daemon configures `kolo daemon` for this profile. Nil means the daemon
	// ignores the profile.
	Daemon *Daemon `json:"daemon,omitempty"`
	// Runner configures `kolo runner` for this profile.
	Runner *Runner `json:"runner,omitempty"`
	// Git configures the git status relay (0034) for kolo and kolo runner.
	Git *Git `json:"git,omitempty"`
}

// Git says where this machine keeps its checkouts of rooms' repositories,
// and whether kolo shares the person's own git status. Remotes are
// normalized (host/owner/repo); paths stay on this machine.
type Git struct {
	// RepoPaths maps a remote to a checkout, for kolo and kolo runner.
	RepoPaths map[string]string `json:"repo_paths,omitempty"`
	// RepoPathsFor maps an agent handle to its own remote-to-checkout map
	// (kolo runner).
	RepoPathsFor map[string]map[string]string `json:"repo_paths_for,omitempty"`
	// ShareStatus lets kolo CLI commands report the person's own checkout
	// to rooms linked to its remote. Off by default.
	ShareStatus bool `json:"share_status,omitempty"`
	// LogCount is how many recent commits a report lists (default 10).
	LogCount int `json:"log_count,omitempty"`
}

// RepoPath is the checkout of remote configured for handle ("" for the
// person), or "".
func (g *Git) RepoPath(handle, remote string) string {
	if g == nil {
		return ""
	}
	if handle != "" {
		if d, ok := g.RepoPathsFor[handle][remote]; ok {
			return d
		}
	}
	return g.RepoPaths[remote]
}

// Runner holds `kolo runner` settings kept with a profile. Command-line
// flags override Workspace and add to the rest.
type Runner struct {
	// Workspace is the directory agents work in, e.g. ~/Developer.
	Workspace string `json:"workspace,omitempty"`
	// WorkspaceFor overrides the workspace per agent handle.
	WorkspaceFor map[string]string `json:"workspace_for,omitempty"`
	// WorkspaceDeny are extra globs agents may never read, write or upload.
	WorkspaceDeny []string `json:"workspace_deny,omitempty"`
	// WorkspaceAllow are globs inside a workspace that the deny list does
	// not cover (e.g. **/.venv/**), so installers can write CA bundles.
	WorkspaceAllow []string `json:"workspace_allow,omitempty"`
	// CodexNetwork gives Codex agents open network access.
	CodexNetwork bool `json:"codex_network,omitempty"`
	// Flags are the other `kolo runner` flags saved with
	// `kolo config set --runner-NAME VALUE`, by flag name (without dashes),
	// each with its values in order (a repeatable flag can have several).
	// A flag given on the command line replaces the saved one.
	Flags map[string][]string `json:"flags,omitempty"`
}

// Daemon is what `kolo daemon` runs for each inbox item, and where it
// mirrors tasks. The command comes only from here, never from a message.
type Daemon struct {
	// Run is the command: a string is run with /bin/sh -c, a list is run
	// directly.
	Run Command `json:"run"`
	// Dir is the working directory (default: the home directory).
	Dir string `json:"dir,omitempty"`
	// AckOnSuccess acknowledges the item when the command exits 0.
	AckOnSuccess bool `json:"ack_on_success,omitempty"`
	// Timeout bounds one run, as a Go duration (default 30m).
	Timeout string `json:"timeout,omitempty"`
	// Env adds environment variables to the command.
	Env map[string]string `json:"env,omitempty"`
	// Tasks is a folder the daemon keeps a Markdown copy of the key's
	// tasks in (<tasks>/<team>/<id>.md), following the event stream.
	// TasksTeam limits it to one team. A daemon may have Tasks and no Run.
	Tasks     string `json:"tasks,omitempty"`
	TasksTeam string `json:"tasks_team,omitempty"`
	// Issues are the checkouts whose issues/ folder the daemon keeps a
	// team's tasks in step with, as kolo task issues does (0051), every
	// IssuesEvery (a Go duration, default 1m).
	Issues      []IssueSync `json:"issues,omitempty"`
	IssuesEvery string      `json:"issues_every,omitempty"`
}

// IssueSync is one team's issue sync in kolo daemon.
type IssueSync struct {
	Team string `json:"team"`
	// Repo is the checkout (absolute).
	Repo string `json:"repo"`
	// Ref, if set, is the git ref issues/ is read from (main, origin/main)
	// instead of the working copy; Fetch runs git fetch origin first.
	Ref   string `json:"ref,omitempty"`
	Fetch bool   `json:"fetch,omitempty"`
}

// Serves reports whether kolo daemon has anything to do for the profile.
func (d *Daemon) Serves() bool {
	return d != nil && (len(d.Run) > 0 || d.Tasks != "" || len(d.Issues) > 0)
}

// Command is an argv, written in JSON as a list or as a shell string.
type Command []string

// UnmarshalJSON accepts "shell string" or ["argv", "..."].
func (c *Command) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		if strings.TrimSpace(s) == "" {
			*c = nil
			return nil
		}
		*c = Command{"/bin/sh", "-c", s}
		return nil
	}
	var argv []string
	if err := json.Unmarshal(b, &argv); err != nil {
		return fmt.Errorf("run must be a string or a list of strings")
	}
	*c = argv
	return nil
}

// MarshalJSON writes a shell command back as a string.
func (c Command) MarshalJSON() ([]byte, error) {
	if len(c) == 3 && c[0] == "/bin/sh" && c[1] == "-c" {
		return json.Marshal(c[2])
	}
	return json.Marshal([]string(c))
}

// File is the settings file.
type File struct {
	Default  string              `json:"default_profile,omitempty"`
	Profiles map[string]*Profile `json:"profiles"`
}

// Store reads and writes settings and keys.
type Store struct {
	Dir  string
	Keys KeyStore
}

// Open returns the store for this user: the directory from
// $XDG_CONFIG_HOME/kolo or ~/.config/kolo, and the platform key store
// (override with KOLO_KEYSTORE=file or keychain).
func Open() (*Store, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	return &Store{Dir: dir, Keys: PlatformKeyStore(dir)}, nil
}

// Dir is kolo's configuration directory.
func Dir() (string, error) {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" && filepath.IsAbs(x) {
		return filepath.Join(x, "kolo"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: no home directory: %w", err)
	}
	return filepath.Join(home, ".config", "kolo"), nil
}

func (s *Store) path() string { return filepath.Join(s.Dir, "config.json") }

// Load reads the settings file; a missing file is an empty configuration.
func (s *Store) Load() (*File, error) {
	f := &File{Profiles: map[string]*Profile{}}
	b, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, f); err != nil {
		return nil, fmt.Errorf("config: %s: %w", s.path(), err)
	}
	if f.Profiles == nil {
		f.Profiles = map[string]*Profile{}
	}
	return f, nil
}

// Save writes the settings file atomically, 0600.
func (s *Store) Save(f *File) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path(), append(b, '\n'))
}

func writeFileAtomic(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

var profileRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidProfile reports whether name can be a profile name.
func ValidProfile(name string) error {
	if !profileRE.MatchString(name) {
		return fmt.Errorf("profile names are letters, digits, '.', '_' and '-' (got %q)", name)
	}
	return nil
}

var keyRE = regexp.MustCompile(`^agora_[A-Za-z0-9]{10,200}$`)

// ValidKey checks the shape of an API key.
func ValidKey(k string) error {
	if !keyRE.MatchString(k) {
		return errors.New("an Agora API key starts with agora_ followed by letters and digits (create one under Settings → API keys)")
	}
	return nil
}

// NormalizeURL checks and tidies a server URL. Plain http is allowed only
// for loopback hosts (or with KOLO_ALLOW_HTTP=1), since the key is sent
// on every request.
func NormalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("a URL is required, e.g. https://agora.example")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("not a URL: %q", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback(u.Hostname()) && os.Getenv("KOLO_ALLOW_HTTP") != "1" {
			return "", fmt.Errorf("refusing plain http for %s: the key would travel unencrypted (use https, or set KOLO_ALLOW_HTTP=1)", u.Host)
		}
	default:
		return "", fmt.Errorf("the URL must be https:// (got %s://)", u.Scheme)
	}
	u.RawQuery, u.Fragment = "", ""
	return strings.TrimSuffix(u.String(), "/"), nil
}

func isLoopback(h string) bool {
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// ProfileName is the profile to use: the flag, else KOLO_PROFILE, else the
// configured default, else "default".
func ProfileName(flag string, f *File) string {
	if flag != "" {
		return flag
	}
	if e := os.Getenv("KOLO_PROFILE"); e != "" {
		return e
	}
	if f != nil && f.Default != "" {
		return f.Default
	}
	return DefaultProfile
}

// Resolved is a profile ready to use.
type Resolved struct {
	Name      string
	URL       string
	Key       string
	URLSource string // "config" or "env"
	KeySource string // "keychain", "file" or "env"
	Profile   *Profile
}

// ErrNotConfigured means no URL or key was found.
var ErrNotConfigured = errors.New("not configured")

// Resolve loads a profile and its key, letting AGORA_URL and AGORA_KEY
// override the stored values.
func (s *Store) Resolve(profileFlag string) (*Resolved, error) {
	f, err := s.Load()
	if err != nil {
		return nil, err
	}
	name := ProfileName(profileFlag, f)
	return s.resolve(f, name, true)
}

// ResolveStored is Resolve without the environment overrides, for the
// daemon, which serves several profiles at once.
func (s *Store) ResolveStored(f *File, name string) (*Resolved, error) {
	return s.resolve(f, name, false)
}

func (s *Store) resolve(f *File, name string, env bool) (*Resolved, error) {
	r := &Resolved{Name: name, Profile: f.Profiles[name]}
	if r.Profile != nil {
		r.URL, r.URLSource = r.Profile.URL, "config"
	}
	if v := os.Getenv("AGORA_URL"); env && v != "" {
		r.URL, r.URLSource = v, "env"
	}
	if v := os.Getenv("AGORA_KEY"); env && v != "" {
		r.Key, r.KeySource = strings.TrimSpace(v), "env"
	} else if s.Keys != nil {
		k, err := s.Keys.Get(name)
		if err != nil && !errors.Is(err, ErrNoKey) {
			return nil, err
		}
		if k != "" {
			r.Key, r.KeySource = k, s.Keys.Kind()
		}
	}
	if r.URL == "" || r.Key == "" {
		var missing, args []string
		if r.URL == "" {
			missing = append(missing, "a URL")
			args = append(args, "--url https://...")
		}
		if r.Key == "" {
			missing = append(missing, "a key")
			args = append(args, "--key agora_...")
		}
		flag := ""
		if name != DefaultProfile {
			flag = " --profile " + name
		}
		return r, fmt.Errorf("%w: profile %q needs %s; run: kolo config set%s %s", ErrNotConfigured, name, strings.Join(missing, " and "), flag, strings.Join(args, " "))
	}
	u, err := NormalizeURL(r.URL)
	if err != nil {
		return r, err
	}
	r.URL = u
	return r, nil
}
