package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/detect"
)

const helpRunnerModels = `usage: kolo runner models [--refresh] [--dir DIR] [--json]

Lists the OpenCode models the runner reports to Agora, read on this
computer as the runner reads them: every provider's from opencode models,
and for OpenRouter only the active models that can call tools, from
opencode models openrouter --verbose, with their context, output limit and
price per million tokens. It also saves the list in the runner's folder
(default ~/.local/share/agora-runner), which the runner reports when
OpenCode can't list its models.

--refresh first runs opencode models --refresh, which fetches OpenCode's
catalog from models.dev (the runner does that once when it starts). The
running runner picks up the new list within 10 minutes, or at once after
kolo runner reload.
`

func runnerModels(a *app, args []string) error {
	f := newFlags("runner models")
	refresh := f.Bool("refresh", false, "run opencode models --refresh first (network)")
	dir := f.String("dir", "", "runner directory (default ~/.local/share/agora-runner)")
	asJSON := f.Bool("json", false, "print JSON")
	if pos, err := f.parse(args); err != nil {
		return subHelp(a, err, helpRunnerModels)
	} else if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	d := &detect.Detector{Only: []string{cli.OpenCode}, CacheDir: orDefaultDir(*dir),
		Logf: func(format string, args ...any) { fmt.Fprintf(a.stderr, "kolo: "+format+"\n", args...) }}
	if d.Bin(cli.OpenCode) == "" {
		return fmt.Errorf("opencode is not installed on this computer (or not on PATH or in ~/.opencode/bin)")
	}
	if *refresh {
		if err := d.RefreshOpenCode(a.ctx); err != nil {
			return fmt.Errorf("opencode models --refresh: %v", err)
		}
	}
	info, ok := d.Get(a.ctx)[cli.OpenCode]
	if !ok {
		return fmt.Errorf("opencode --version failed")
	}
	if *asJSON {
		if info.ModelInfo == nil {
			info.ModelInfo = []detect.ModelInfo{}
		}
		b, _ := json.Marshal(info)
		return a.printJSON(b)
	}
	detail := map[string]detect.ModelInfo{}
	for _, m := range info.ModelInfo {
		detail[m.ID] = m
	}
	for _, id := range info.Models {
		m, ok := detail[id]
		if !ok {
			a.printf("%s\n", id)
			continue
		}
		var parts []string
		if m.Name != "" {
			parts = append(parts, m.Name)
		}
		if m.Context > 0 {
			parts = append(parts, fmt.Sprintf("%d ctx", m.Context))
		}
		if m.Cost != nil {
			parts = append(parts, fmt.Sprintf("$%g/$%g per Mtok", m.Cost.Input, m.Cost.Output))
		}
		a.printf("%s  %s\n", id, strings.Join(parts, " · "))
	}
	stale := ""
	if info.ModelsStale {
		stale = " (OpenCode couldn't list them: this is the list saved earlier)"
	}
	a.printf("\nopencode %s: %d models, %d of them on OpenRouter%s\n", info.Version, len(info.Models), len(info.ModelInfo), stale)
	return nil
}
