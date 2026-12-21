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

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	tu "github.com/Kolonnade/Agora/internal/testutil"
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
	run.ws = &Workspace{Dir: ws, Scratch: ws, Deny: DenyPatterns(ws, t.TempDir(), DefaultWorkspaceDeny)}
	lm, err := r.serveMCP(context.Background(), run, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lm.Close()
	cs, err := connectLocal(t, lm.URL, key)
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
	cs2, err := connectLocal(t, lm2.URL, key)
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
