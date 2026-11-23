package web

import (
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/shortid"
	"github.com/Kolonnade/Agora/internal/store"
)

// TestArtifactDeletionPages (0077): the owner deletes from the danger zone;
// the artifact is gone for everyone else at once (page, list, card,
// content), its page shows the owner "deleted, restorable until …" with
// Restore, /a lists it under Pending deletion, and Restore brings it back
// shared as before.
func TestArtifactDeletionPages(t *testing.T) {
	e := newEnv(t)
	studio := e.createRoom(e.alex, "Studio")
	e.addMember(studio, e.alex, e.jonas)
	id := e.newArtifact(e.alex, "Quokka report", "Numbers", nil)
	e.shareArtifact(e.alex, id, map[string]any{"room": studio})
	if code := e.apiJSON("POST", "/api/v1/artifacts/"+id+"/access", e.alex, map[string]any{"member": "@" + e.mina.Handle, "role": "editor"}, nil); code != http.StatusOK {
		t.Fatalf("share editor: %d", code)
	}
	if code := e.apiJSON("POST", "/api/v1/rooms/"+studio+"/messages", e.alex, map[string]any{"body": "See /a/" + id}, nil); code != http.StatusCreated {
		t.Fatalf("post: %d", code)
	}
	page := "/a/" + shortid.Of(id)

	// Only the owner gets the danger zone.
	owner := expect(t, e.get(page, e.alex), 200, "data-artifact-danger", `action="/a/`+shortid.Of(id)+`/delete"`, "Delete artifact", "14 days, on")
	if strings.Contains(e.get(page, e.mina).Body.String(), "data-artifact-danger") || strings.Contains(e.get(page, e.jonas).Body.String(), "data-artifact-danger") {
		t.Fatal("a non-owner sees the danger zone")
	}
	frame := html.UnescapeString(frameSrc.FindStringSubmatch(owner)[1])
	jonasFrame := html.UnescapeString(frameSrc.FindStringSubmatch(e.get(page, e.jonas).Body.String())[1])

	// An editor can't delete it; nor can another site.
	expect(t, e.post(page+"/delete", e.mina, url.Values{}), http.StatusForbidden)
	if w := e.req("POST", page+"/delete", e.alex, url.Values{}, "https://evil.example"); w.Code != http.StatusForbidden {
		t.Fatalf("cross-site delete: %d", w.Code)
	}
	expect(t, e.get(page, e.mina), 200)

	w := e.post(page+"/delete", e.alex, url.Values{})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != page {
		t.Fatalf("delete: %d %q", w.Code, w.Header().Get("Location"))
	}

	// The owner sees it deleted, with Restore and nothing of the artifact.
	body := expect(t, e.get(page, e.alex), 200, "data-artifact-pending", "Deleted, restorable until", `action="/a/`+shortid.Of(id)+`/restore"`, "Restore artifact")
	if strings.Contains(body, "artifact-frame") || strings.Contains(body, "data-artifact-danger") {
		t.Fatal("the pending page shows the artifact")
	}
	// Everyone else: plain not found, no list row, a neutral card, no content.
	expect(t, e.get(page, e.mina), 404)
	expect(t, e.get(page, e.jonas), 404)
	if strings.Contains(e.get(page, e.jonas).Body.String(), "Quokka") {
		t.Fatal("the not-found page names it")
	}
	for _, m := range []store.Member{e.mina, e.jonas} {
		if b := expect(t, e.get("/a", m), 200); strings.Contains(b, "Quokka report") || strings.Contains(b, "data-artifact-pending-list") {
			t.Errorf("%s's /a lists it", m.Handle)
		}
	}
	room := expect(t, e.get("/r/"+studio, e.jonas), 200, `data-artifact-card="`+id+`" data-artifact-locked>`)
	if strings.Contains(room, "Quokka report") {
		t.Fatal("the room card still shows it")
	}
	expect(t, e.get("/r/"+studio, e.alex), 200, `data-artifact-card="`+id+`" data-artifact-locked>`)
	for _, f := range []string{frame, jonasFrame} {
		if c := e.get(f, store.Member{}); c.Code != http.StatusNotFound {
			t.Fatalf("content after delete: %d", c.Code)
		}
	}
	expect(t, e.get("/search?q=quokka", e.alex), 200)
	if strings.Contains(e.get("/search?q=quokka", e.alex).Body.String(), `href="/a/`+shortid.Of(id)+`"`) {
		t.Fatal("search finds it")
	}
	// The owner's /a lists it as pending, with Restore.
	expect(t, e.get("/a", e.alex), 200, "data-artifact-pending-list", "Pending deletion · 1", "Quokka report", "Restorable until", `action="/a/`+shortid.Of(id)+`/restore"`)
	// Nobody else can restore it.
	expect(t, e.post(page+"/restore", e.mina, url.Values{}), 404)

	// Restore: back, shared as before.
	w = e.post(page+"/restore", e.alex, url.Values{})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != page {
		t.Fatalf("restore: %d %q", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get(page, e.alex), 200, "artifact-frame", "data-artifact-danger")
	expect(t, e.get(page, e.jonas), 200, "Quokka report")
	expect(t, e.get(page, e.mina), 200, "Quokka report")
	if b := expect(t, e.get("/a", e.alex), 200, "Quokka report"); strings.Contains(b, "data-artifact-pending-list") {
		t.Fatal("still pending on /a")
	}
	expect(t, e.get("/r/"+studio, e.jonas), 200, `<span class="artifact-card-title">Quokka report</span>`)
}
