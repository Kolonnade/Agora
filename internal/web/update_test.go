package web

import (
	"strings"
	"testing"
)

// A newer release (0204) heads the admin's Account section, always visible;
// nobody else sees it, and it hides none of the usual essentials.
func TestSideAccountUpdate(t *testing.T) {
	e := newEnv(t)
	e.createRoom(e.alex, "home")
	admin, member := e.alex, e.mina
	if !admin.IsAdmin {
		admin, member = member, admin
	}
	const link = `<li><a class="side-link side-update" href="https://github.com/Kolonnade/Agora/releases/tag/v1.1.0" target="_blank" rel="noopener noreferrer"`
	latest := ""
	e.ui.cfg.Update = func() (string, string) {
		return latest, "https://github.com/Kolonnade/Agora/releases/tag/v1.1.0"
	}
	if body := expect(t, e.get("/agents", admin), 200); strings.Contains(body, "side-update") {
		t.Fatal("an update shows when there is none")
	}
	latest = "1.1.0"
	body := expect(t, e.get("/settings/profile", admin), 200, link, "Update to 1.1.0",
		`<li><a class="side-link" href="/teams"`, `<li><a class="side-link" href="/a" data-side-artifacts`,
		`<li data-account-more><a class="side-link" href="/settings/keys"`)
	if strings.Index(body, "side-update") > strings.Index(body, `href="/teams"`) {
		t.Error("the update isn't first")
	}
	if body := expect(t, e.get("/settings/profile", member), 200); strings.Contains(body, "side-update") {
		t.Error("a member who isn't the admin sees the update")
	}
}
