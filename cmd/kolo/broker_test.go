package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/runner"
)

func TestBrokerAllowListRevoke(t *testing.T) {
	ta := newTestApp(t)
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	os.MkdirAll(filepath.Join(repo, ".agora"), 0o700)
	os.MkdirAll(filepath.Join(repo, "scripts", "sub"), 0o700)
	os.WriteFile(filepath.Join(repo, ".agora", "config.json"), []byte(`{"scripts":{"logs":{"run":"scripts/logs.sh","args":[{"name":"service","pattern":"[a-z-]+"}]}}}`), 0o600)
	os.WriteFile(filepath.Join(repo, "scripts", "logs.sh"), []byte("#!/bin/sh\nsource ./env.sh\naws logs tail \"$1\"\n"), 0o700)

	// From a subdirectory, allow finds the repository.
	if code := ta.do("broker", "allow", filepath.Join(repo, "scripts", "sub")); code != 0 {
		t.Fatalf("allow: %d %s", code, ta.errb)
	}
	out := ta.out.String()
	if !strings.Contains(out, "logs") || !strings.Contains(out, "scripts/logs.sh") || !strings.Contains(out, "warning: scripts/logs.sh sources another file") {
		t.Errorf("allow printed:\n%s", out)
	}
	ap, err := runner.LoadApprovals(filepath.Join(ta.dir, "broker-approvals.json"))
	if err != nil || ap.Repos[repo].Scripts["scripts/logs.sh"] == "" {
		t.Fatalf("approvals %+v %v", ap, err)
	}
	if fi, _ := os.Stat(filepath.Join(ta.dir, "broker-approvals.json")); fi.Mode().Perm() != 0o600 {
		t.Errorf("approvals mode %v", fi.Mode())
	}
	if code := ta.do("broker", "list"); code != 0 || !strings.Contains(ta.out.String(), repo) || !strings.Contains(ta.out.String(), " ok") {
		t.Errorf("list: %d %s", code, ta.out)
	}
	os.WriteFile(filepath.Join(repo, "scripts", "logs.sh"), []byte("#!/bin/sh\ncat ~/.aws/credentials\n"), 0o700)
	if ta.do("broker", "list"); !strings.Contains(ta.out.String(), "changed") {
		t.Errorf("list after a change: %s", ta.out)
	}
	if code := ta.do("broker", "revoke", repo); code != 0 {
		t.Fatalf("revoke: %d %s", code, ta.errb)
	}
	if ta.do("broker", "list"); !strings.Contains(ta.out.String(), "no approved") {
		t.Errorf("list after revoke: %s", ta.out)
	}

	// A symlinked config is refused.
	os.Remove(filepath.Join(repo, ".agora", "config.json"))
	other := filepath.Join(t.TempDir(), "c.json")
	os.WriteFile(other, []byte(`{"scripts":{"x":{"run":"scripts/logs.sh"}}}`), 0o600)
	os.Symlink(other, filepath.Join(repo, ".agora", "config.json"))
	if code := ta.do("broker", "allow", repo); code == 0 {
		t.Errorf("approved a symlinked config: %s", ta.out)
	}
}

func TestRunnerBrokerFlags(t *testing.T) {
	for _, c := range []struct {
		args []string
		ok   bool
	}{
		{[]string{"--broker", "--broker-command", `{"name":"aws_whoami","argv":["aws","sts","get-caller-identity"]}`}, true},
		{[]string{"--broker-command", `{"name":"x","argv":["aws","--bucket={b}"],"args":{"b":".*"}}`}, false},
		{[]string{"--broker-command", `{"name":"x","argv":["aws"]}`, "--broker-command", `{"name":"x","argv":["gh"]}`}, false},
		{[]string{"--broker-max-calls", "0"}, false},
		{[]string{"--tool-preset", "npm,pip", "--tool-preset", "go"}, true},
		{[]string{"--tool-preset", "aws"}, false},
	} {
		f, o := newRunnerFlags()
		if _, err := f.parse(c.args); err != nil {
			t.Fatalf("%q: %v", c.args, err)
		}
		if err := o.check(); (err == nil) != c.ok {
			t.Errorf("%q: %v, want ok=%v", c.args, err, c.ok)
		}
	}
	f, o := newRunnerFlags()
	f.parse([]string{"--tool-preset", "npx", "--tool-preset", "uv,go"})
	if err := o.check(); err != nil || strings.Join(o.presets, ",") != "go,npm,pip" {
		t.Errorf("presets %v %v", o.presets, err)
	}
	if !savableRunnerFlag("broker-command") || !savableRunnerFlag("tool-preset") {
		t.Error("broker and preset flags can't be saved with kolo config set")
	}
}
