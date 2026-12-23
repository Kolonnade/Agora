package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/channel"
)

// TestSessionAllow: the owner approves a checkout's actions file, and a
// change needs another approval (0230).
func TestSessionAllow(t *testing.T) {
	fx := newDoctorFixture(t)
	ta := fx.ta
	t.Chdir(fx.home)
	file := filepath.Join(fx.repo, channel.ActionsFile)
	if code := ta.do("session", "allow", fx.repo); code == 0 || !strings.Contains(ta.errb.String(), "no .agora/actions.json") {
		t.Fatalf("nothing to approve: %d %s", code, ta.errb)
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	doctor := func(want string) {
		t.Helper()
		ta.do("doctor")
		if !strings.Contains(ta.out.String(), want) {
			t.Errorf("doctor doesn't say %q:\n%s", want, ta.out)
		}
	}
	write(`{"actions":[{"name":"check","description":"Check","command":["scripts/verify.sh","-v"]},{"name":"look","description":"Look","prompt":"Look at it"}]}`)
	doctor("is not approved, so sessions here don't offer its actions")
	doctor("kolo session allow " + fx.repo)
	if err := os.MkdirAll(filepath.Join(fx.repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A folder inside a checkout means the checkout.
	if code := ta.do("session", "allow", filepath.Join(fx.repo, "scripts")); code != 0 {
		t.Fatalf("allow: %d %s", code, ta.errb)
	}
	out := ta.out.String()
	for _, want := range []string{"check", `"scripts/verify.sh" "-v"`, "warning:", "Look at it", "approved:"} {
		if !strings.Contains(out, want) {
			t.Errorf("allow doesn't show %q:\n%s", want, out)
		}
	}
	path := filepath.Join(ta.dir, "action-approvals.json")
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("approvals file: %v %v", fi, err)
	}
	doctor("is approved and unchanged")
	write(`{"actions":[]}`)
	doctor("changed since it was approved")
	write(`{"actions":[{"name":"deploy","description":"x","command":["true"]}]}`)
	doctor("is not valid")
	if code := ta.do("session", "allow", fx.repo); code == 0 {
		t.Error("an invalid file was approved")
	}
	if code := ta.do("session", "revoke", fx.repo); code != 0 {
		t.Fatalf("revoke: %s", ta.errb)
	}
	ap, err := channel.LoadActionApprovals(path)
	if err != nil || len(ap.Checkouts) != 0 {
		t.Errorf("after revoke: %+v %v", ap, err)
	}
}
