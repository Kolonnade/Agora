package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// The server refuses "file" (it can't read the agent's disk), and kolo's
// middleware turns each into an asset id in the call's room (0197).
func TestLocalFiles(t *testing.T) {
	f := "plans/index.html"
	if err := checkNoFile([]artifactFile{{Path: "index.html", File: &f}}); err == nil || !strings.Contains(err.Error(), "kolo") {
		t.Errorf("server took a file entry: %v", err)
	}
	var got []string
	up := func(_ context.Context, room, path string) (string, error) {
		got = append(got, room+":"+path)
		if path == "bad" {
			return "", errors.New("outside")
		}
		return "asset-1", nil
	}
	raw := json.RawMessage(`{"title":"P","files":[{"path":"index.html","file":"plans/index.html"},{"path":"a.css","content":"x"}]}`)
	out, changed, err := uploadFiles(context.Background(), raw, up, "studio")
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	if !strings.Contains(string(out), `"asset":"asset-1"`) || strings.Contains(string(out), `"file"`) || got[0] != "studio:plans/index.html" {
		t.Errorf("%s %v", out, got)
	}
	if _, _, err := uploadFiles(context.Background(), json.RawMessage(`{"room":"r","files":[{"path":"index.html","file":"bad"}]}`), up, ""); err == nil {
		t.Error("an upload error was ignored")
	}
	if _, changed, _ := uploadFiles(context.Background(), json.RawMessage(`{"files":[{"path":"index.html","content":"x"}]}`), up, ""); changed {
		t.Error("changed a call without file entries")
	}
}
