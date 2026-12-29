package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
)

// "Run your agents": how to run your own agents on your own computer, a
// one-click runner key, the kolo downloads, and the runners you have.

// koloTargets are the kolo builds served at /downloads/kolo-<os>-<arch>.
var koloTargets = []struct{ OS, Arch, Label string }{
	{"darwin", "arm64", "macOS, Apple silicon"},
	{"darwin", "amd64", "macOS, Intel"},
	{"linux", "arm64", "Linux, ARM64"},
	{"linux", "amd64", "Linux, x86-64"},
}

func koloFile(os, arch string) string { return "kolo-" + os + "-" + arch }

// download is one kolo build as the page lists it.
type download struct {
	Label, File, URL, SHA256 string
	Size                     int64
}

// sumCache remembers each download's SHA-256 until the file changes.
type sumCache struct {
	mu   sync.Mutex
	sums map[string]cachedSum
}

type cachedSum struct {
	mod  time.Time
	size int64
	sum  string
}

// sum returns the file's SHA-256 in hex, or "" when it cannot be read.
func (c *sumCache) sum(path string, fi os.FileInfo) string {
	c.mu.Lock()
	if s, ok := c.sums[path]; ok && s.mod.Equal(fi.ModTime()) && s.size == fi.Size() {
		c.mu.Unlock()
		return s.sum
	}
	c.mu.Unlock()
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	sum := hex.EncodeToString(h.Sum(nil))
	c.mu.Lock()
	if c.sums == nil {
		c.sums = map[string]cachedSum{}
	}
	c.sums[path] = cachedSum{mod: fi.ModTime(), size: fi.Size(), sum: sum}
	c.mu.Unlock()
	return sum
}

// downloads lists the kolo builds present in DOWNLOADS_DIR.
func (u *UI) downloads() []download {
	if u.cfg.DownloadsDir == "" {
		return nil
	}
	var out []download
	for _, t := range koloTargets {
		name := koloFile(t.OS, t.Arch)
		p := filepath.Join(u.cfg.DownloadsDir, name)
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		sum := u.sums.sum(p, fi)
		if sum == "" {
			continue
		}
		out = append(out, download{Label: t.Label, File: name, URL: "/downloads/" + name, SHA256: sum, Size: fi.Size()})
	}
	return out
}

// serveDownload serves a kolo build, or SHA256SUMS for all of them. It needs
// no sign-in: the binaries are not secret, and a fresh machine fetches them
// with curl.
func (u *UI) serveDownload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	if name == "SHA256SUMS" {
		ds := u.downloads()
		if len(ds) == 0 {
			u.notFound(w, r)
			return
		}
		var b strings.Builder
		for _, d := range ds {
			fmt.Fprintf(&b, "%s  %s\n", d.SHA256, d.File)
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = io.WriteString(w, b.String())
		return
	}
	known := false
	for _, t := range koloTargets {
		if name == koloFile(t.OS, t.Arch) {
			known = true
		}
	}
	if !known || u.cfg.DownloadsDir == "" {
		u.notFound(w, r)
		return
	}
	f, err := os.Open(filepath.Join(u.cfg.DownloadsDir, name))
	if err != nil {
		u.notFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		u.notFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", `attachment; filename="`+name+`"`)
	h.Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, name, fi.ModTime(), f)
}

// --- the page ---

type runnersData struct {
	BaseURL   string
	Downloads []download
	Runners   []runnerRow
	Agents    []agentRow
	Created   *createdRunner
	Error     string
	// QueueTTL says how long a mention waits for a runner ("" when forever).
	QueueTTL string
	// Install is the one-command setup (connect.go).
	Install string
	// Commands for each step, with this server's URL filled in.
	Mac, Linux, Config, Workspace, Start, Launchd, Systemd string
}

type runnerRow struct {
	Name, Host, Label, Version, Seen, SeenISO string
	Online                                    bool
	Runtimes                                  []string
	// Action revokes its key; Remove removes the runner (0088).
	Action, Remove string
	// Concurrency is the runner's cap (0: not reported); Draining lists
	// the pids of workers draining after a reload (0038).
	Concurrency int
	Draining    []int
	// Pipeline: it takes the pipeline's build and merge jobs (kolo
	// runner --pipeline, 0050).
	Pipeline bool
	// Tasks are the pipeline tasks whose worktree is on it (0055).
	Tasks []runnerTaskRow
	// Env is its computer in one line, Notes the owner's notes for it,
	// and Pinned the handles of the agents pinned to it (0067).
	Env, Notes string
	Pinned     []string
}

// runnerTaskRow is a pipeline task pinned to a runner, linked to its thread.
type runnerTaskRow struct{ Title, Status, URL, Short string }

type createdRunner struct {
	Label, Secret string
}

// apiRunner is one runner from GET /api/v1/agents/runtimes.
type apiRunner struct {
	KeyID    string          `json:"key_id"`
	Name     string          `json:"name"`
	Hostname string          `json:"hostname"`
	Version  string          `json:"version"`
	KeyLabel string          `json:"key_label"`
	Runtimes json.RawMessage `json:"runtimes"`
	SeenAt   time.Time       `json:"seen_at"`
	Online   bool            `json:"online"`
	// Concurrency and Workers: the runner's cap and its worker processes.
	Concurrency int                  `json:"concurrency"`
	Workers     []store.RunnerWorker `json:"workers"`
	Kinds       []string             `json:"kinds"`
	Tasks       []store.RunnerTask   `json:"tasks"`
	// What its computer has, the owner's notes, and the agents pinned to
	// it (0067).
	Environment *store.RunnerEnvironment `json:"environment"`
	Notes       string                   `json:"notes"`
	Agents      []string                 `json:"agents"`
}

// runtimeList turns a runner's report into "claude 2.1.3" items.
func runtimeList(raw json.RawMessage) []string {
	var m map[string]struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	var out []string
	for name, rt := range m {
		s := name
		if v := strings.TrimSpace(rt.Version); v != "" {
			s += " " + v
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

func (u *UI) runnersPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.renderRunners(w, r, v, http.StatusOK, nil, "")
}

func (u *UI) renderRunners(w http.ResponseWriter, r *http.Request, v *viewer, status int, created *createdRunner, errMsg string) {
	side, _, err := u.sidebar(r.Context(), v, "", "agents")
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	base := u.cfg.BaseURL
	d := &runnersData{BaseURL: base, Downloads: u.downloads(), Created: created, Error: errMsg, Install: u.InstallCommand()}
	if u.cfg.RunQueueTTL > 0 {
		d.QueueTTL = duration(u.cfg.RunQueueTTL)
	}
	d.Mac = "arch=$(uname -m | sed 's/x86_64/amd64/')\n" +
		"curl -fLO " + base + "/downloads/kolo-darwin-$arch\n" +
		"curl -fsS " + base + "/downloads/SHA256SUMS | grep \" kolo-darwin-$arch$\" | shasum -a 256 -c\n" +
		"sudo install -d /usr/local/bin && sudo install -m 0755 kolo-darwin-$arch /usr/local/bin/kolo"
	d.Linux = "arch=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')\n" +
		"curl -fLO " + base + "/downloads/kolo-linux-$arch\n" +
		"curl -fsS " + base + "/downloads/SHA256SUMS | grep \" kolo-linux-$arch$\" | sha256sum -c\n" +
		"sudo install -m 0755 kolo-linux-$arch /usr/local/bin/kolo"
	d.Config = "kolo config set --profile agora --url " + base + " --key -"
	d.Workspace = "kolo config set --profile agora --workspace ~/Developer \\\n  --workspace-deny '~/Developer/private/**'   # optional: more paths to keep from agents"
	d.Start = "kolo runner --profile agora"
	d.Launchd = "kolo runner --profile agora --print-launchd > ~/Library/LaunchAgents/dev.kolonnade.kolo.runner.plist\n" +
		"launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/dev.kolonnade.kolo.runner.plist"
	d.Systemd = "mkdir -p ~/.config/systemd/user\n" +
		"kolo runner --profile agora --print-systemd > ~/.config/systemd/user/kolo-runner.service\n" +
		"systemctl --user daemon-reload && systemctl --user enable --now kolo-runner.service\n" +
		"loginctl enable-linger $USER   # keep it running while you are logged out"

	res := u.apiCall(r, "GET", "/api/v1/agents/runtimes", nil)
	if res.OK() {
		var out struct {
			Runners []apiRunner `json:"runners"`
		}
		_ = res.Decode(&out)
		now := v.Now.In(v.Loc)
		for _, rn := range out.Runners {
			row := runnerRow{Name: rn.Name, Host: rn.Hostname, Label: rn.KeyLabel, Version: rn.Version, Online: rn.Online,
				Runtimes: runtimeList(rn.Runtimes), Seen: ago(rn.SeenAt.In(v.Loc), now), SeenISO: rn.SeenAt.UTC().Format(time.RFC3339),
				Action: "/agents/runners/" + url.PathEscape(rn.KeyID) + "/revoke", Remove: "/agents/runners/" + url.PathEscape(rn.KeyID) + "/removal", Concurrency: rn.Concurrency,
				Pipeline: slices.Contains(rn.Kinds, store.KindTaskReview), Env: rn.Environment.Summary(), Notes: rn.Notes, Pinned: rn.Agents}
			for _, t := range rn.Tasks {
				row.Tasks = append(row.Tasks, runnerTaskRow{Title: t.Title, Status: t.Status, Short: shortTaskID(t.ID),
					URL: roomURL(t.Room) + "/t/" + url.PathEscape(t.MessageID)})
			}
			for _, w := range rn.Workers {
				if rn.Online && w.State == "draining" {
					row.Draining = append(row.Draining, w.Pid)
				}
			}
			if row.Name == "" {
				row.Name = row.Host
			}
			d.Runners = append(d.Runners, row)
		}
	} else if d.Error == "" {
		d.Error = "Agora could not list your runners: " + res.Message()
	}
	agents, _ := u.listAgents(r)
	for _, a := range agents {
		if row := agentRowOf(a, v.M.ID); row.Mine && !row.Disabled {
			d.Agents = append(d.Agents, row)
		}
	}

	p := &page{Title: "Run your agents · Agora", Me: &v.M, Side: side, Heading: "Settings", Data: d}
	if created != nil {
		// The secret is in this response only: nothing may keep it.
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
	} else if status == http.StatusOK {
		q := r.URL.Query()
		switch q.Get("done") {
		case "revoked":
			p.Notice = &notice{Kind: "success", Title: "Runner key revoked.", Text: "That runner stopped at once. Its agents wait for another runner."}
		case "removed", "removing":
			text := "Agora forgot it and revoked its runner key."
			if q.Get("done") == "removing" {
				text = "It was online, so it was told to remove itself: it finishes its runs in progress, unloads its service, revokes its own key and deletes its profile. It claims nothing more meanwhile."
			} else if q.Get("key") == "kept" {
				text = "Agora forgot it. It used your own API key, not a runner key, so that key still works: revoke it under API keys if you no longer use it."
			}
			if n, _ := strconv.Atoi(q.Get("unpinned")); n == 1 {
				text += " The agent pinned to it now runs on any of your runners."
			} else if n > 1 {
				text += " The " + strconv.Itoa(n) + " agents pinned to it now run on any of your runners."
			}
			p.Notice = &notice{Kind: "success", Title: "Runner removed.", Text: text}
		}
	}
	u.render(w, r, status, "runners", p)
}

// createRunnerKey makes a key with the runner preset (agents:run only, no
// expiry) and shows it once with the setup steps.
func (u *UI) createRunnerKey(w http.ResponseWriter, r *http.Request, v *viewer) {
	_ = r.ParseForm()
	base := strings.TrimSpace(r.PostFormValue("label"))
	if base == "" {
		base = "runner"
	}
	p := authzPrincipal{v}.principal()
	var msg string
	for i := 1; i <= 20; i++ {
		label := base
		if i > 1 {
			label = fmt.Sprintf("%s-%d", base, i)
		}
		k, secret, status, m := u.cfg.API.CreateKey(r, p, api.KeyRequest{Label: label, Preset: "runner", MentionPolicy: "owner"})
		if status == 0 {
			u.renderRunners(w, r, v, http.StatusOK, &createdRunner{Label: k.Label, Secret: secret}, "")
			return
		}
		msg = m
		if status != http.StatusConflict {
			break
		}
	}
	u.renderRunners(w, r, v, http.StatusUnprocessableEntity, nil, "The runner key was not created. "+msg)
}

func (u *UI) revokeRunner(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "DELETE", "/api/v1/keys/"+url.PathEscape(r.PathValue("id")), nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/agents/runners?done=revoked", http.StatusSeeOther)
}

// removeRunner removes one of the viewer's runners (0088): an offline one
// is forgotten and its runner key revoked at once; an online one is told
// to remove itself at its next heartbeat. Either way it leaves the list and
// the agents pinned to it are unpinned.
func (u *UI) removeRunner(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "DELETE", "/api/v1/runners/"+url.PathEscape(r.PathValue("id")), nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	var out store.RemovedRunner
	_ = res.Decode(&out)
	q := url.Values{"done": {"removed"}}
	if out.Pending {
		q.Set("done", "removing")
	} else if !out.RunnerKey {
		q.Set("key", "kept")
	}
	if n := len(out.Unpinned); n > 0 {
		q.Set("unpinned", strconv.Itoa(n))
	}
	http.Redirect(w, r, "/agents/runners?"+q.Encode(), http.StatusSeeOther)
}

func shortTaskID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
