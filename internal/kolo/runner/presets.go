package runner

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/Kolonnade/Karyatid/confine"
)

// Tool presets (0022) make package managers and toolchains work inside the
// outer sandbox, for runs with a shell: each tool's caches and install
// prefixes point into the agent's scratch directory for the room
// (<scratch>/.tools/<tool>), its registry hosts are added to the network
// allow list, and the shared caches in the home folder it would otherwise
// write stop being writable, so one agent can't poison a cache another
// agent or the owner builds from. Installed toolchains stay read only. No
// preset passes a credential: publishing, pushing images and anything else
// that needs one goes through the broker.

// toolPreset is one tool's in-sandbox setup.
type toolPreset struct {
	// env are NAME=<relative path or value>; a value starting with "@/"
	// is a path under the preset's folder.
	env   []string
	hosts []string
	// homeCaches are shared caches in the home folder (relative) that
	// stop being writable.
	homeCaches []string
	// readOnly are absolute paths made read only (Homebrew's prefix).
	readOnly []string
}

var toolPresets = map[string]toolPreset{
	"npm": {
		env: []string{"npm_config_cache=@/npm/cache", "npm_config_prefix=@/npm/prefix", "npm_config_update_notifier=false",
			"npm_config_fund=false", "YARN_CACHE_FOLDER=@/yarn", "npm_config_store_dir=@/pnpm-store", "COREPACK_HOME=@/corepack"},
		hosts:      []string{"registry.npmjs.org", "registry.yarnpkg.com", "repo.yarnpkg.com"},
		homeCaches: []string{".npm"},
	},
	"pip": {
		env: []string{"PIP_CACHE_DIR=@/pip", "UV_CACHE_DIR=@/uv", "PIPX_HOME=@/pipx", "PIPX_BIN_DIR=@/pipx/bin",
			"PYTHONUSERBASE=@/python", "PIP_DISABLE_PIP_VERSION_CHECK=1"},
		hosts:      []string{"pypi.org", "files.pythonhosted.org"},
		homeCaches: []string{".cache/pip", ".cache/uv"},
	},
	"go": {
		env:        []string{"GOPATH=@/go", "GOMODCACHE=@/go/pkg/mod", "GOCACHE=@/go-build"},
		hosts:      []string{"proxy.golang.org", "sum.golang.org"},
		homeCaches: []string{"Library/Caches/go-build", "go/pkg/mod"},
	},
	"cargo": {
		env:        []string{"CARGO_HOME=@/cargo"},
		hosts:      []string{"crates.io", "index.crates.io", "static.crates.io"},
		homeCaches: []string{".cargo/registry"},
	},
	"gem": {
		env:   []string{"GEM_HOME=@/gem", "GEM_SPEC_CACHE=@/gem/specs", "BUNDLE_USER_HOME=@/bundle"},
		hosts: []string{"rubygems.org", "index.rubygems.org"},
	},
	// Homebrew: info, search and the like work; installing changes the
	// machine, so the prefix is read only and `brew install` goes through
	// the broker.
	"brew": {
		env: []string{"HOMEBREW_CACHE=@/homebrew/cache", "HOMEBREW_LOGS=@/homebrew/logs", "HOMEBREW_NO_AUTO_UPDATE=1",
			"HOMEBREW_NO_ANALYTICS=1", "HOMEBREW_NO_INSTALL_CLEANUP=1", "HOMEBREW_NO_ENV_HINTS=1"},
		hosts:    []string{"formulae.brew.sh"},
		readOnly: []string{"/opt/homebrew", "/usr/local/Homebrew", "/usr/local/Cellar", "/usr/local/Caskroom", "/home/linuxbrew/.linuxbrew"},
	},
}

// ToolPresetNames are the presets, sorted.
func ToolPresetNames() []string {
	var out []string
	for n := range toolPresets {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// ParseToolPresets reads --tool-preset values (repeatable or
// comma-separated; "all" for every one).
func ParseToolPresets(vals []string) ([]string, error) {
	var out []string
	for _, v := range vals {
		for _, n := range strings.Split(v, ",") {
			n = strings.ToLower(strings.TrimSpace(n))
			switch {
			case n == "":
			case n == "all":
				out = append(out, ToolPresetNames()...)
			case n == "npx" || n == "pnpm" || n == "yarn":
				out = append(out, "npm")
			case n == "uv" || n == "pipx":
				out = append(out, "pip")
			default:
				if _, ok := toolPresets[n]; !ok {
					return nil, fmt.Errorf("unknown tool preset %q (have %s, or all)", n, strings.Join(ToolPresetNames(), ", "))
				}
				out = append(out, n)
			}
		}
	}
	sort.Strings(out)
	return slices.Compact(out), nil
}

// ToolsDir is where a run's tool presets keep caches: <scratch>/.tools.
func ToolsDir(scratch string) string { return filepath.Join(scratch, ".tools") }

// presetsFor are the presets that apply to a run: only runs with a shell.
func (r *Runner) presetsFor(run *Run) []toolPreset {
	if len(r.ToolPresets) == 0 || run.access() == AccessChat {
		return nil
	}
	var out []toolPreset
	for _, n := range r.ToolPresets {
		if p, ok := toolPresets[n]; ok {
			out = append(out, p)
		}
	}
	return out
}

// presetEnv are the variables the run's presets set.
func (r *Runner) presetEnv(run *Run, scratch string) []string {
	dir := ToolsDir(scratch)
	var env []string
	for _, p := range r.presetsFor(run) {
		for _, kv := range p.env {
			n, v, _ := strings.Cut(kv, "=")
			if rest, ok := strings.CutPrefix(v, "@/"); ok {
				v = filepath.Join(dir, rest)
			}
			env = append(env, n+"="+v)
		}
	}
	return env
}

// presetHosts are the registry hosts the run's presets add.
func (r *Runner) presetHosts(run *Run) []string {
	var out []string
	for _, p := range r.presetsFor(run) {
		out = append(out, p.hosts...)
	}
	return out
}

// presetJail applies the run's presets to its sandbox: the tools folder is
// open (the deny list, anchored at the scratch directory when it is the
// workspace, would otherwise refuse a cached package's test key), shared
// home caches become read only, and Homebrew's prefix is read only.
func (r *Runner) presetJail(run *Run, j *confine.Jail, scratch string) {
	ps := r.presetsFor(run)
	if len(ps) == 0 {
		return
	}
	j.Allow = append(j.Allow, ToolsDir(scratch)+"/**")
	for _, p := range ps {
		for _, c := range p.homeCaches {
			abs := filepath.Join(r.Home, c)
			if i := slices.Index(j.RW, abs); i >= 0 {
				j.RW = slices.Delete(j.RW, i, i+1)
				j.RO = append(j.RO, abs)
			}
		}
		for _, d := range p.readOnly {
			if exists(d) {
				j.ReadOnly = append(j.ReadOnly, d)
			}
		}
	}
}
