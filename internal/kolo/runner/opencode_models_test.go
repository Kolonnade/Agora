package runner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/detect"
)

// fakeOpenCode is an opencode that lists lmstudio and OpenRouter models,
// with the fixture as its verbose OpenRouter list; it fails every listing
// while $dir/fail exists, and records --refresh in $dir/refreshed.
func fakeOpenCode(t *testing.T, dir string) string {
	t.Helper()
	fixture, err := filepath.Abs("testdata/opencode-openrouter-verbose.txt")
	if err != nil {
		t.Fatal(err)
	}
	return script(t, dir, "opencode", `d=`+dir+`
case "$*" in
--version) echo 1.19.6 ;;
"models --refresh") echo refreshed >> "$d/refreshed" ;;
*) [ -e "$d/fail" ] && { echo "boom" >&2; exit 1; }
   case "$*" in
   "models openrouter --verbose") cat `+fixture+` ;;
   models) printf 'opencode/big-pickle\nlmstudio/qwen/qwen3.6-27b\nopenrouter/~anthropic/claude-fable-latest\nopenrouter/perplexity/sonar\n' ;;
   esac ;;
esac`)
}

// A runner with OpenCode refreshes OpenCode's catalog once when it starts,
// reports the OpenRouter models with their details, and keeps the list in
// its folder.
func TestRunnerReportsOpenCodeModels(t *testing.T) {
	s := newSetup(t, cli.OpenCode, `echo '{}'`)
	s.r.Detector.Bins[cli.OpenCode] = fakeOpenCode(t, s.bin)
	ready := make(chan struct{})
	s.r.OnReady = func() {
		select {
		case <-ready:
		default:
			close(ready)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.r.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("not ready")
	}
	deadline := time.Now().Add(5 * time.Second)
	var detail []any
	for time.Now().Before(deadline) {
		for _, r := range s.f.requests() {
			if r.Path != "/api/v1/runner/heartbeat" {
				continue
			}
			rts, _ := r.Body["runtimes"].(map[string]any)
			oc, _ := rts[cli.OpenCode].(map[string]any)
			detail, _ = oc["model_info"].([]any)
		}
		if len(detail) > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(detail) != 12 {
		t.Fatalf("model_info %v", detail)
	}
	first, _ := detail[0].(map[string]any)
	if first["id"] != "openrouter/~anthropic/claude-fable-latest" || first["name"] != "Claude Fable Latest" || first["context"] != float64(1000000) {
		t.Errorf("first %v", first)
	}
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(s.bin, "refreshed")); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if b, _ := os.ReadFile(filepath.Join(s.bin, "refreshed")); string(b) != "refreshed\n" {
		t.Errorf("refreshed once at start: %q", b)
	}
	if _, err := os.Stat(filepath.Join(s.dir, detect.OpenCodeModelsFile)); err != nil {
		t.Errorf("no saved list in the runner's folder: %v", err)
	}
}
