package web

import (
	"io/fs"
	"strings"
	"testing"

	webroot "github.com/Kolonnade/Agora/web"
)

// TestShellPageNeverScrolls: the app shell is one screen and only its panes
// scroll. A #fragment jump (the team page's ?done=saved#s-team-settings), a
// focus or scrollIntoView must not scroll the page itself and push the whole
// shell up. html must stop body's overflow reaching the viewport and body
// must clip, and agora.js puts the page back where :has or clip is missing.
func TestShellPageNeverScrolls(t *testing.T) {
	css, err := fs.ReadFile(webroot.Files, "static/css/agora.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"html:has(> body.app) { overflow: hidden; }",
		"body.app { height: 100%; overflow: hidden; overflow: clip; }",
	} {
		if !strings.Contains(string(css), want) {
			t.Errorf("agora.css lacks %q", want)
		}
	}
	js, err := fs.ReadFile(webroot.Files, "static/js/agora.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), "window.addEventListener('scroll', vv ? fit : unshift, false);") {
		t.Error("agora.js does not put a shifted app page back")
	}
	// An on-screen keyboard shrinks only the visual viewport: the shell
	// follows it so the composer stays above the keyboard.
	if !strings.Contains(string(js), "vv.addEventListener('resize', fit, false);") {
		t.Error("agora.js does not fit the app shell above an on-screen keyboard")
	}
	// body's min-height: 100% would keep it the full window's height.
	if !strings.Contains(string(js), "d.body.style.minHeight = short ? '0' : '';") {
		t.Error("agora.js does not lift body's min-height while the keyboard is open")
	}
}
