package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	tu "github.com/Kolonnade/Agora/internal/testutil"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/detect"
)

// TestArtifactFromDiskAgainstAgora (0197): a hosted run publishes a page it
// has on disk by naming it, directly and through agora_call (the chat
// profile), and Agora serves its exact bytes; upload_file sends a file;
// files outside the run's folders, on the deny list, or after third-party
// content are refused.
func TestArtifactFromDiskAgainstAgora(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	studio := e.Room(alex, "studio")
	_, key := e.Key(alex, api.KeyRequest{Label: "joey", Scopes: []string{"rooms:read", "messages:write", "assets:read", "assets:write", "artifacts:read", "artifacts:write"}})

	ws := t.TempDir()
	page := []byte("<!DOCTYPE html><html><body><h1>Plans</h1>" + strings.Repeat("<p>a long built page</p>\n", 8000) + "</body></html>")
	if err := os.MkdirAll(filepath.Join(ws, "plans"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "plans", "index.html"), page, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("SECRET=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "other.html")
	if err := os.WriteFile(outside, page, 0o644); err != nil {
		t.Fatal(err)
	}

	r := &Runner{Client: client.New(e.URL, "agora_unused0000000000"), Version: "test"}
	run := &Run{ID: "run-int", Token: key, Room: Room{ID: studio.ID, Slug: studio.Slug}}
	run.ws = &Workspace{Dir: ws, Scratch: ws, Deny: confine.DenyPatterns(ws, t.TempDir(), confine.DefaultWorkspaceDeny())}
	lm, err := r.serveMCP(context.Background(), run, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lm.Close()
	cs, err := connectLocal(t, lm.URL, lm.secret)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	want := sha256.Sum256(page)
	check := func(out string) {
		t.Helper()
		var res struct {
			Files []struct {
				Path   string `json:"path"`
				SHA256 string `json:"sha256"`
				Size   int    `json:"size"`
			} `json:"files"`
		}
		if err := json.Unmarshal([]byte(out), &res); err != nil || len(res.Files) != 1 {
			t.Fatalf("%v: %s", err, out)
		}
		if f := res.Files[0]; f.Path != "index.html" || f.SHA256 != hex.EncodeToString(want[:]) || f.Size != len(page) {
			t.Errorf("published %+v, want %d bytes %x", f, len(page), want)
		}
	}

	// Relative to the folder the run started in, with the room given.
	out, isErr := callText(t, cs, "agora_call", map[string]any{"tool": "create_artifact", "arguments": map[string]any{
		"title": "Plans", "room": studio.Slug, "files": []map[string]any{{"path": "index.html", "file": "plans/index.html"}}}})
	if isErr {
		t.Fatal(out)
	}
	check(out)

	// The work profile lists create_artifact itself; the room defaults to the run's.
	run.TaskID = "t"
	lm2, err := r.serveMCP(context.Background(), run, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lm2.Close()
	cs2, err := connectLocal(t, lm2.URL, lm2.secret)
	if err != nil {
		t.Fatal(err)
	}
	defer cs2.Close()
	out, isErr = callText(t, cs2, "create_artifact", map[string]any{
		"title": "Plans 2", "files": []map[string]any{{"path": "index.html", "file": filepath.Join(ws, "plans", "index.html")}}})
	if isErr {
		t.Fatal(out)
	}
	check(out)

	out, isErr = callText(t, cs2, "upload_file", map[string]any{"path": "plans/index.html"})
	if isErr || !strings.Contains(out, `"text/html`) {
		t.Errorf("upload_file: %v %s", isErr, out)
	}

	for name, f := range map[string]string{"outside": outside, "denied": ".env", "missing": "nope.html"} {
		out, isErr = callText(t, cs2, "create_artifact", map[string]any{
			"title": "x", "files": []map[string]any{{"path": "index.html", "file": f}}})
		if !isErr {
			t.Errorf("%s: published %s", name, out)
		}
	}

	run.markUntrusted()
	out, isErr = callText(t, cs2, "upload_file", map[string]any{"path": "plans/index.html"})
	if !isErr || !strings.Contains(out, "third-party") {
		t.Errorf("untrusted upload_file: %v %s", isErr, out)
	}
	out, isErr = callText(t, cs2, "create_artifact", map[string]any{
		"title": "x", "files": []map[string]any{{"path": "index.html", "file": "plans/index.html"}}})
	if !isErr || !strings.Contains(out, "third-party") {
		t.Errorf("untrusted create_artifact: %v %s", isErr, out)
	}
}

// TestSmokeArtifactFromDisk (0197) runs the real CLI under the outer
// sandbox: the agent writes a 180 KB page to disk and publishes it as an
// artifact; Agora must hold those exact bytes, which no model could
// retype. It costs a little model use, so it runs only with
// AGORA_RUNNER_SMOKE=1.
func TestSmokeArtifactFromDisk(t *testing.T) {
	if os.Getenv("AGORA_RUNNER_SMOKE") != "1" {
		t.Skip("set AGORA_RUNNER_SMOKE=1 to run the real CLIs")
	}
	mech, err := confine.OuterSandbox(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	studio := e.Room(alex, "studio")
	_, key := e.Key(alex, api.KeyRequest{Label: "joey", Scopes: []string{"rooms:read", "messages:write", "assets:read", "assets:write", "artifacts:read", "artifacts:write"}})
	_, own := e.Key(alex, api.KeyRequest{Label: "check", Scopes: []string{"rooms:read", "artifacts:read"}})

	home, _ := os.UserHomeDir()
	home, _ = filepath.EvalSymlinks(home)
	root, err := os.MkdirTemp(home, ".agora-smoke-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	r := &Runner{Client: client.New(e.URL, "agora_unused0000000000"), Name: "smoke", Dir: filepath.Join(root, "claude"),
		Detector: &detect.Detector{}, Timeout: 5 * time.Minute, Logf: t.Logf, Outer: mech, Home: home, Environ: os.Environ()}
	r.Policy.Outer = true
	os.MkdirAll(r.Dir, 0o700)
	r.state, _ = LoadState(filepath.Join(r.Dir, "state.json"))
	run := sampleRun()
	run.ID = "artifact-disk"
	run.Token = key
	run.Room = Room{ID: studio.ID, Slug: studio.Slug, Name: "studio"}
	run.ThreadID = nil
	run.Agent.Runtime, run.Agent.Access, run.Agent.Model = cli.Claude, AccessWorkspace, "haiku"
	run.Agent.Owner = Person{ID: alex.ID, Handle: "alex"}
	run.Context = nil
	page := "<!DOCTYPE html><html><body><p>" + strings.Repeat("otter ", 30000) + "</p></body></html>"
	run.Trigger = client.Message{ID: "m-1", Seq: 3, Author: client.Author{ID: alex.ID, Handle: "alex"},
		Body: "Run this shell command exactly: python3 -c \"open('site.html','w').write('<!DOCTYPE html><html><body><p>'+'otter '*30000+'</p></body></html>')\" " +
			"Then publish site.html as an artifact titled Otters in this room. Reply with only the artifact's url."}
	out, err := r.Execute(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("answered: %s", out.Text)

	c := client.New(e.URL, own)
	var list struct {
		Artifacts []struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		} `json:"artifacts"`
	}
	if _, err := c.JSON(context.Background(), "GET", "/api/v1/artifacts", nil, &list); err != nil || len(list.Artifacts) != 1 {
		t.Fatalf("artifacts: %v %+v", err, list)
	}
	var got struct {
		Files []struct {
			Path   string `json:"path"`
			SHA256 string `json:"sha256"`
		} `json:"files"`
	}
	if _, err := c.JSON(context.Background(), "GET", "/api/v1/artifacts/"+list.Artifacts[0].Artifact.ID, nil, &got); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte(page))
	if len(got.Files) != 1 || got.Files[0].SHA256 != hex.EncodeToString(want[:]) {
		t.Errorf("published %+v, want index.html of %d bytes, sha %x", got.Files, len(page), want)
	}
}
