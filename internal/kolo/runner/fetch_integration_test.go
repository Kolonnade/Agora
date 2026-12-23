package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	tu "github.com/Kolonnade/Agora/internal/testutil"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/detect"
)

// TestFetchFileAgainstAgora serves the run's MCP tools locally over a real
// Agora: fetch_file saves an earlier message's image, another member's
// upload, as its original bytes, and is refused a file in a room the
// agent's key is not in.
func TestFetchFileAgainstAgora(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	studio := e.Room(alex, "studio", blake)
	private := e.Room(blake, "private")
	png := tu.PNG(t, 600, 400)
	sunset := e.As(blake).Upload(studio.Slug, "mission-sunset.png", "image/png", png)
	e.As(blake).Post(studio.Slug, "here is the sunset", map[string]any{"attachments": []string{sunset.ID}})
	e.As(alex).Post(studio.Slug, "later message")
	plans := e.As(blake).Upload(private.Slug, "plans.txt", "text/plain", []byte("private plans"))
	_, key := e.AgentKey(alex, "joey")

	r := &Runner{Client: client.New(e.URL, "agora_unused0000000000"), Version: "test"}
	run := &Run{ID: "run-int", Token: key}
	rf, err := newRunFiles(t.TempDir(), r.runClient(run), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rf.Close()
	lm, err := r.serveMCP(context.Background(), run, rf)
	if err != nil {
		t.Fatal(err)
	}
	defer lm.Close()
	cs, err := connectLocal(t, lm.URL, lm.secret)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	out, isErr := callText(t, cs, "fetch_file", map[string]any{"asset_id": sunset.ID})
	if isErr {
		t.Fatal(out)
	}
	var res struct {
		Saved Saved `json:"saved"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if filepath.Dir(res.Saved.Path) != rf.Dir || !strings.HasSuffix(res.Saved.Path, "-mission-sunset.png") || res.Saved.ContentType != "image/png" {
		t.Errorf("saved %+v", res.Saved)
	}
	b, err := os.ReadFile(res.Saved.Path)
	if err != nil || !bytes.Equal(b, png) {
		t.Errorf("not the original bytes (%d of %d): %v", len(b), len(png), err)
	}

	out, isErr = callText(t, cs, "fetch_file", map[string]any{"asset_id": plans.ID})
	if !isErr {
		t.Errorf("fetched a file from a room the agent is not in: %s", out)
	}
	ents, _ := os.ReadDir(rf.Dir)
	if len(ents) != 1 {
		t.Errorf("folder holds %d files", len(ents))
	}
}

// TestSmokeFiles runs the real CLIs under the outer sandbox against a test
// Agora: the agent reads the trigger's attachment from the run's files
// folder with its shell, saves an earlier message's file with fetch_file
// and reads that too. It costs a little model use, so it runs only with
// AGORA_RUNNER_SMOKE=1 (AGORA_RUNNER_SMOKE_RUNTIMES picks runtimes).
func TestSmokeFiles(t *testing.T) {
	if os.Getenv("AGORA_RUNNER_SMOKE") != "1" {
		t.Skip("set AGORA_RUNNER_SMOKE=1 to run the real CLIs")
	}
	mech, err := confine.OuterSandbox(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	studio := e.Room(alex, "studio", blake)
	older := e.As(blake).Upload(studio.Slug, "older.txt", "text/plain", []byte("the older word is marmalade-6612\n"))
	e.As(blake).Post(studio.Slug, "an older file", map[string]any{"attachments": []string{older.ID}})
	att := e.As(blake).Upload(studio.Slug, "note.txt", "text/plain", []byte("the magic word is periwinkle-4471\n"))
	_, key := e.AgentKey(alex, "joey")

	home, _ := os.UserHomeDir()
	home, _ = filepath.EvalSymlinks(home)
	root, err := os.MkdirTemp(home, ".agora-smoke-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	rts := []string{cli.Claude}
	if v := os.Getenv("AGORA_RUNNER_SMOKE_RUNTIMES"); v != "" {
		rts = strings.Split(v, ",")
	}
	models := map[string]string{cli.Claude: "haiku", cli.OpenCode: "opencode/big-pickle"}
	for _, rt := range rts {
		t.Run(rt, func(t *testing.T) {
			r := &Runner{Client: client.New(e.URL, "agora_unused0000000000"), Name: "smoke", Dir: filepath.Join(root, rt),
				Detector: &detect.Detector{}, Timeout: 5 * time.Minute, Logf: t.Logf, Outer: mech, Home: home, Environ: os.Environ()}
			r.Policy.Outer = true
			os.MkdirAll(r.Dir, 0o700)
			r.state, _ = LoadState(filepath.Join(r.Dir, "state.json"))
			run := sampleRun()
			run.ID = "files-" + rt
			run.Token = key
			run.Room = Room{ID: studio.ID, Slug: studio.Slug, Name: "studio"}
			run.ThreadID = nil
			run.Agent.Runtime, run.Agent.Access, run.Agent.Model = rt, AccessWorkspace, models[rt]
			run.Agent.Owner = Person{ID: alex.ID, Handle: "alex"}
			run.Context = nil
			run.Trigger = client.Message{ID: "m-1", Seq: 3, Author: client.Author{ID: alex.ID, Handle: "alex"},
				Attachments: []client.Asset{{ID: att.ID, Filename: "note.txt", ContentType: "text/plain", Size: att.Size, Status: "ready"}},
				Body: "1. Read the attached note.txt from disk with a shell command (cat) and find the magic word. " +
					"2. Call the agora MCP tool fetch_file with asset_id " + older.ID + ", then read the saved file with cat and find the older word. " +
					"Reply with only the two words, separated by a space."}
			out, err := r.Execute(context.Background(), run)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s answered: %s", rt, out.Text)
			if !strings.Contains(out.Text, "periwinkle-4471") || !strings.Contains(out.Text, "marmalade-6612") {
				t.Errorf("%s did not read both files", rt)
			}
			if ms, _ := filepath.Glob(filepath.Join(r.Dir, "*", "*", "ag_*")); len(ms) != 0 {
				t.Errorf("files folder outlived the run: %v", ms)
			}
		})
	}
}
