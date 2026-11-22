package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/skills"
)

const helpSkill = `usage: kolo skill install [--claude | --codex | --opencode | --dir DIR] [--project] [--force] [--profile name] [--json]
       kolo skill update [--force] [--profile name] [--json]
       kolo skill status [--profile name] [--json]

The Agora skill teaches your own agent (Claude Code, Codex, OpenCode) to
set up and operate Agora and kolo on this computer: connecting, the
runner, updates, the pipeline, teams and tasks, troubleshooting, and what
to ask you before doing. The profile's server publishes it at
<server>/skills/agora/ (SKILL.md and references/), as
<server>/skills/agora.tar.gz and with a manifest at <server>/skills/agora.json,
so it always matches that server's build.

install downloads it, checks every file against the manifest, and puts it:

  --claude (default)  ~/.claude/skills/agora/, or with --project
                      <repo>/.claude/skills/agora/
  --codex             ~/.codex/skills/agora/ and a pointer to it in
                      ~/.codex/AGENTS.md; with --project
                      <repo>/.codex/skills/agora/ and <repo>/AGENTS.md
  --opencode          ~/.config/opencode/skills/agora/ and a pointer in
                      ~/.config/opencode/AGENTS.md; with --project
                      <repo>/.opencode/skills/agora/ and <repo>/AGENTS.md
  --dir DIR           DIR/agora/, nothing else

--project installs into the git repository you are in (its top folder).
The pointer is one marked line, replaced on the next install. An install
records the server and the skill's digest in .kolo-skill.json in the
skill's folder. A folder that kolo did not install (your own copy, or a
symlink to one) is left alone unless --force.

update refreshes every copy kolo installed (in your home folder, and in
the repository you are in) that differs from the server's; a copy you
changed by hand is left alone unless --force. status shows each copy and
whether it is current (current, out_of_date, modified, unknown). kolo
update and kolo doctor say when a copy is out of date.
`

// skillMarker is the file an install leaves in the skill's folder.
const skillMarker = ".kolo-skill.json"

type skillMark struct {
	Name        string    `json:"name"`
	Server      string    `json:"server"`
	SHA256      string    `json:"sha256"`
	Harness     string    `json:"harness"`
	InstalledAt time.Time `json:"installed_at"`
}

// skillTarget is one place the skill can be installed.
type skillTarget struct {
	Harness string `json:"harness"`
	Scope   string `json:"scope"` // user, project or dir
	Dir     string `json:"dir"`
	// Pointer is the AGENTS.md that gets a line pointing at the skill.
	Pointer string `json:"pointer,omitempty"`
	// PointTo is how the pointer names the skill's SKILL.md.
	PointTo string `json:"-"`
}

// skillTargetFor says where install puts the skill.
func skillTargetFor(harness, home, project, dir string) skillTarget {
	name := skills.Name
	if dir != "" {
		d := filepath.Join(dir, name)
		return skillTarget{Harness: "dir", Scope: "dir", Dir: d}
	}
	type where struct{ user, proj, userPtr string }
	w := map[string]where{
		"claude":   {filepath.Join(home, ".claude", "skills"), filepath.Join(".claude", "skills"), ""},
		"codex":    {filepath.Join(home, ".codex", "skills"), filepath.Join(".codex", "skills"), filepath.Join(home, ".codex", "AGENTS.md")},
		"opencode": {filepath.Join(home, ".config", "opencode", "skills"), filepath.Join(".opencode", "skills"), filepath.Join(home, ".config", "opencode", "AGENTS.md")},
	}[harness]
	if project != "" {
		t := skillTarget{Harness: harness, Scope: "project", Dir: filepath.Join(project, w.proj, name)}
		if harness != "claude" {
			t.Pointer = filepath.Join(project, "AGENTS.md")
			t.PointTo = filepath.ToSlash(filepath.Join(w.proj, name, "SKILL.md"))
		}
		return t
	}
	t := skillTarget{Harness: harness, Scope: "user", Dir: filepath.Join(w.user, name), Pointer: w.userPtr}
	if t.Pointer != "" {
		t.PointTo = filepath.Join(t.Dir, "SKILL.md")
	}
	return t
}

// knownSkillTargets are the places update and status look: each harness's
// user folder, and the repository at project if any.
func knownSkillTargets(home, project string) []skillTarget {
	var out []skillTarget
	for _, h := range []string{"claude", "codex", "opencode"} {
		out = append(out, skillTargetFor(h, home, "", ""))
		if project != "" {
			out = append(out, skillTargetFor(h, home, project, ""))
		}
	}
	return out
}

// gitTop is the top folder of the git repository dir is in, or "".
func gitTop(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// serverURL is the profile's server URL (AGORA_URL overrides); no key is
// needed, the skill is public.
func (a *app) serverURL(f *flags) (string, error) {
	if v := os.Getenv("AGORA_URL"); v != "" {
		return config.NormalizeURL(v)
	}
	st, err := a.openStore()
	if err != nil {
		return "", err
	}
	file, err := st.Load()
	if err != nil {
		return "", err
	}
	name := a.profileName(f, file)
	p := file.Profiles[name]
	if p == nil || p.URL == "" {
		return "", fmt.Errorf("profile %q has no server URL: kolo connect <url>, or kolo config set --url <url>", name)
	}
	return p.URL, nil
}

// fetchSkill downloads the manifest and the tarball and checks every file.
func fetchSkill(ctx context.Context, base string) (*skills.Manifest, map[string][]byte, error) {
	m, err := fetchSkillManifest(ctx, base)
	if err != nil {
		return nil, nil, err
	}
	body, err := httpGet(ctx, strings.TrimSuffix(base, "/")+m.Tarball, 4<<20)
	if err != nil {
		return nil, nil, err
	}
	fsm, err := untarSkill(body, m.Name)
	if err != nil {
		return nil, nil, err
	}
	sum, _ := skills.Digest(fsm)
	if sum != m.SHA256 {
		return nil, nil, fmt.Errorf("the skill from %s does not match its manifest (sha256 %s, want %s)", base, short12(sum), short12(m.SHA256))
	}
	return m, fsm, nil
}

func fetchSkillManifest(ctx context.Context, base string) (*skills.Manifest, error) {
	b, err := httpGet(ctx, strings.TrimSuffix(base, "/")+"/skills/"+skills.Name+".json", 1<<20)
	if err != nil {
		return nil, err
	}
	var m skills.Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("the skill manifest from %s: %w", base, err)
	}
	if m.Name != skills.Name || m.SHA256 == "" || !strings.HasPrefix(m.Tarball, "/skills/") {
		return nil, fmt.Errorf("the skill manifest from %s is not one kolo understands", base)
	}
	return &m, nil
}

func httpGet(ctx context.Context, u string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", client.UserAgent)
	res, err := (&http.Client{}).Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("GET %s: 404: this server does not publish the Agora skill yet (it needs a build with 0056)", u)
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", u, res.Status)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("GET %s: more than %d bytes", u, limit)
	}
	return b, nil
}

// untarSkill reads <name>/<file> regular files from a gzipped tar, refusing
// anything else.
func untarSkill(b []byte, name string) (map[string][]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	out := map[string][]byte{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		p := path.Clean(h.Name)
		rel, ok := strings.CutPrefix(p, name+"/")
		if h.Typeflag != tar.TypeReg || !ok || rel == "" || strings.HasPrefix(rel, "../") || path.IsAbs(p) || strings.Contains(rel, "\\") {
			return nil, fmt.Errorf("the skill's archive has an unexpected entry %q", h.Name)
		}
		data, err := io.ReadAll(io.LimitReader(tr, 1<<20+1))
		if err != nil {
			return nil, err
		}
		if len(data) > 1<<20 {
			return nil, fmt.Errorf("the skill's archive entry %q is too large", h.Name)
		}
		out[rel] = data
	}
	if _, ok := out["SKILL.md"]; !ok {
		return nil, errors.New("the skill's archive has no SKILL.md")
	}
	return out, nil
}

// readInstalled reads an installed copy's files (not the marker) and its
// marker, if any.
func readInstalled(dir string) (map[string][]byte, *skillMark, error) {
	fi, err := os.Lstat(dir)
	if err != nil {
		return nil, nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			dir = real
		}
	}
	files := map[string][]byte{}
	var mark *skillMark
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != dir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if rel == skillMarker {
			var m skillMark
			if json.Unmarshal(b, &m) == nil {
				mark = &m
			}
			return nil
		}
		if strings.HasPrefix(path.Base(rel), ".") {
			return nil
		}
		files[rel] = b
		return nil
	})
	return files, mark, err
}

// skillInstall is one installed copy as status shows it.
type skillInstall struct {
	skillTarget
	// State: current, out_of_date, modified (changed since kolo installed
	// it), not_kolo (a copy kolo did not install), unknown (no server).
	State  string `json:"state"`
	SHA256 string `json:"sha256"`
	Server string `json:"server,omitempty"`
}

// skillInstalls finds the installed copies and compares them with want
// (the server's digest; "" when unknown).
func skillInstalls(home, project, want string) []skillInstall {
	out := []skillInstall{}
	for _, t := range knownSkillTargets(home, project) {
		files, mark, err := readInstalled(t.Dir)
		if err != nil || len(files) == 0 {
			continue
		}
		sum, _ := skills.Digest(files)
		in := skillInstall{skillTarget: t, SHA256: sum}
		switch {
		case mark == nil:
			in.State = "not_kolo"
		case mark.SHA256 != sum:
			in.State, in.Server = "modified", mark.Server
		case want == "":
			in.State, in.Server = "unknown", mark.Server
		case sum == want:
			in.State, in.Server = "current", mark.Server
		default:
			in.State, in.Server = "out_of_date", mark.Server
		}
		if mark == nil && want != "" && sum == want {
			in.State = "current"
		}
		out = append(out, in)
	}
	return out
}

// writeSkill puts files into t.Dir, replacing what kolo installed there
// before, and adds the pointer.
func writeSkill(t skillTarget, m *skills.Manifest, files map[string][]byte, server string, force bool) error {
	if fi, err := os.Lstat(t.Dir); err == nil {
		_, mark, _ := readInstalled(t.Dir)
		switch {
		case fi.Mode()&os.ModeSymlink != 0 && !force:
			return fmt.Errorf("%s is a symlink to your own copy of the skill; kolo leaves it alone (remove it, or --force to replace the link)", t.Dir)
		case !fi.IsDir() && fi.Mode()&os.ModeSymlink == 0:
			return fmt.Errorf("%s exists and is not a folder", t.Dir)
		case mark == nil && !force && fi.Mode()&os.ModeSymlink == 0:
			return fmt.Errorf("%s holds a copy of the skill kolo did not install; kolo leaves it alone (--force replaces it)", t.Dir)
		}
	}
	parent := filepath.Dir(t.Dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(parent, "."+skills.Name+".new-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for rel, b := range files {
		p := filepath.Join(tmp, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			return err
		}
	}
	mk, _ := json.MarshalIndent(skillMark{Name: m.Name, Server: server, SHA256: m.SHA256, Harness: t.Harness, InstalledAt: time.Now().UTC().Truncate(time.Second)}, "", "  ")
	if err := os.WriteFile(filepath.Join(tmp, skillMarker), append(mk, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	old := ""
	if _, err := os.Lstat(t.Dir); err == nil {
		old = tmp + ".old"
		if err := os.Rename(t.Dir, old); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, t.Dir); err != nil {
		if old != "" {
			_ = os.Rename(old, t.Dir)
		}
		return err
	}
	if old != "" {
		_ = os.RemoveAll(old)
	}
	if t.Pointer != "" {
		return addSkillPointer(t.Pointer, t.PointTo)
	}
	return nil
}

const skillPointerMark = "<!-- kolo skill agora -->"

// addSkillPointer adds (or replaces) the marked line in an AGENTS.md that
// points the agent at the skill.
func addSkillPointer(file, skillMD string) error {
	line := skillPointerMark + " For anything about Agora or kolo (rooms, tasks, teams, hosted agents, the kolo runner, the pipeline), read and follow " + skillMD + " and its references/ folder."
	b, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(b) == 0 {
		lines = nil
	}
	found := false
	for i, l := range lines {
		if strings.HasPrefix(l, skillPointerMark) {
			lines[i], found = line, true
		}
	}
	if !found {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, line)
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func short12(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func cmdSkill(a *app, args []string) error {
	if len(args) == 0 {
		return usagef("skill needs install, update or status")
	}
	sub, args := args[0], args[1:]
	f := newFlags("skill " + sub)
	asJSON := f.Bool("json", false, "print JSON")
	var claude, codex, opencode, project *bool
	var dir *string
	var force *bool
	switch sub {
	case "install":
		claude = f.Bool("claude", false, "install for Claude Code (the default)")
		codex = f.Bool("codex", false, "install for Codex, with a pointer in AGENTS.md")
		opencode = f.Bool("opencode", false, "install for OpenCode, with a pointer in AGENTS.md")
		dir = f.String("dir", "", "install into DIR/agora instead")
		project = f.Bool("project", false, "install into the git repository you are in")
		force = f.Bool("force", false, "replace a copy kolo did not install")
	case "update":
		force = f.Bool("force", false, "also replace copies changed by hand")
	case "status":
	default:
		return usagef("skill needs install, update or status, not %q", sub)
	}
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repo := gitTop(wd)
	base, err := a.serverURL(f)
	if err != nil {
		return err
	}
	switch sub {
	case "status":
		want := ""
		m, merr := fetchSkillManifest(a.ctx, base)
		if merr == nil {
			want = m.SHA256
		}
		ins := skillInstalls(home, repo, want)
		if *asJSON {
			out := map[string]any{"server": base, "sha256": want, "installs": ins}
			if merr != nil {
				out["error"] = merr.Error()
			}
			b, _ := json.Marshal(out)
			return a.printJSON(b)
		}
		if merr != nil {
			a.printf("could not read the server's skill: %v\n", merr)
		} else {
			a.printf("%s publishes the Agora skill %s\n", base, short12(want))
		}
		if len(ins) == 0 {
			a.printf("not installed here; install it with: kolo skill install (--codex, --opencode, --project)\n")
		}
		for _, in := range ins {
			a.printf("  %-9s %-8s %-12s %s\n", in.Harness, in.Scope, in.State, in.Dir)
		}
		return nil
	case "install":
		n := 0
		harness := "claude"
		for h, on := range map[string]bool{"claude": *claude, "codex": *codex, "opencode": *opencode} {
			if on {
				n, harness = n+1, h
			}
		}
		if n > 1 || (n == 1 && *dir != "") {
			return usagef("give one of --claude, --codex, --opencode and --dir")
		}
		proj := ""
		if *project {
			if *dir != "" {
				return usagef("--project and --dir contradict each other")
			}
			if proj = repo; proj == "" {
				return usagef("--project: %s is not in a git repository", wd)
			}
		}
		d := *dir
		if strings.HasPrefix(d, "~/") {
			d = filepath.Join(home, d[2:])
		}
		if d != "" {
			if d, err = filepath.Abs(d); err != nil {
				return err
			}
		}
		t := skillTargetFor(harness, home, proj, d)
		m, files, err := fetchSkill(a.ctx, base)
		if err != nil {
			return err
		}
		if err := writeSkill(t, m, files, base, *force); err != nil {
			return err
		}
		if *asJSON {
			b, _ := json.Marshal(map[string]any{"installed": t, "sha256": m.SHA256, "server": base, "files": len(files)})
			return a.printJSON(b)
		}
		a.printf("installed the Agora skill %s from %s in %s (%d files)\n", short12(m.SHA256), base, t.Dir, len(files))
		if t.Pointer != "" {
			a.printf("pointed %s at it\n", t.Pointer)
		}
		return nil
	}
	// update
	m, files, err := fetchSkill(a.ctx, base)
	if err != nil {
		return err
	}
	type result struct {
		Dir    string `json:"dir"`
		Before string `json:"before"`
		Result string `json:"result"`
	}
	results := []result{}
	for _, in := range skillInstalls(home, repo, m.SHA256) {
		r := result{Dir: in.Dir, Before: in.State, Result: "unchanged"}
		switch {
		case in.State == "current":
		case in.State == "not_kolo" && !*force:
			r.Result = "skipped: not installed by kolo"
		case in.State == "modified" && !*force:
			r.Result = "skipped: changed by hand (--force replaces it)"
		default:
			if err := writeSkill(in.skillTarget, m, files, base, true); err != nil {
				r.Result = "failed: " + err.Error()
			} else {
				r.Result = "updated"
			}
		}
		results = append(results, r)
	}
	if *asJSON {
		b, _ := json.Marshal(map[string]any{"server": base, "sha256": m.SHA256, "copies": results})
		return a.printJSON(b)
	}
	if len(results) == 0 {
		a.printf("no installed copy of the Agora skill; install it with: kolo skill install\n")
	}
	for _, r := range results {
		a.printf("%s: %s\n", r.Dir, r.Result)
	}
	return nil
}

// staleSkills names the installed copies that differ from the server's,
// for kolo update and kolo doctor. It changes nothing.
func staleSkills(ctx context.Context, base string) []skillInstall {
	m, err := fetchSkillManifest(ctx, base)
	if err != nil {
		return nil
	}
	home, _ := os.UserHomeDir()
	wd, _ := os.Getwd()
	var out []skillInstall
	for _, in := range skillInstalls(home, gitTop(wd), m.SHA256) {
		if in.State == "out_of_date" {
			out = append(out, in)
		}
	}
	return out
}
