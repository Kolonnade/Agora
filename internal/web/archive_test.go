package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/archive"
)

// Room zip archives on the web (0033): the owner's settings page has an
// Archive card with Download archive and the list of archives, and the
// Retire form a Prepare a zip archive checkbox, ticked by default; a
// member sees neither and can't ask.
func TestRoomArchiveWeb(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "studio")
	e.addMember(slug, e.alex, e.mina)
	if w := e.post("/r/"+slug+"/messages", e.alex, url.Values{"body": {"keep this"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("post: %d", w.Code)
	}
	expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, `id="s-archive"`, `action="/r/`+slug+`/archive"`, "Download archive", "kept for 48 hours",
		`<input type="checkbox" name="archive" value="1" checked>`, "Prepare a zip archive")
	if body := expect(t, e.get("/r/"+slug+"/settings", e.mina), 200); strings.Contains(body, `/archive"`) || strings.Contains(body, `name="archive"`) {
		t.Fatal("archive offered to a member")
	}
	if w := e.post("/r/"+slug+"/archive", e.mina, nil); w.Code != http.StatusForbidden {
		t.Fatalf("member asks: %d", w.Code)
	}
	w := e.post("/r/"+slug+"/archive", e.alex, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/r/"+slug+"/settings?done=archiving#s-archive" {
		t.Fatalf("archive: %d %s", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get("/r/"+slug+"/settings?done=archiving", e.alex), 200, "Preparing a zip archive.", `data-archive-status="preparing"`, "@alex")

	b := &archive.Builder{Store: e.st, Assets: e.ui.cfg.API.Config().Assets, BaseURL: testBase, TempDir: t.TempDir(),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	b.BuildPending(context.Background(), time.Now)
	rm, _ := e.st.RoomFor(context.Background(), slug, e.alex.ID)
	list, err := e.st.RoomArchives(context.Background(), rm.ID, "")
	if err != nil || len(list) != 1 || list[0].Status != "ready" {
		t.Fatalf("archives %+v %v", list, err)
	}
	expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, `data-archive-status="ready"`, `href="`+list[0].Path+`"`, ">Download</a>")
	dl := e.get(list[0].Path, e.alex)
	if dl.Code != http.StatusOK || dl.Header().Get("Content-Type") != "application/zip" || !strings.HasPrefix(dl.Body.String(), "PK") {
		t.Fatalf("download from the page: %d %v", dl.Code, dl.Header())
	}
	if dl := e.get(list[0].Path, e.mina); dl.Code != http.StatusNotFound {
		t.Fatalf("member downloads: %d", dl.Code)
	}

	// Retiring with the box ticked asks for another; unticked, no archive.
	w = e.post("/r/"+slug+"/retire", e.alex, url.Values{"archive": {"1"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/r/"+slug+"/settings?done=archiving#s-archive" {
		t.Fatalf("retire with archive: %d %s", w.Code, w.Header().Get("Location"))
	}
	if list, _ = e.st.RoomArchives(context.Background(), rm.ID, ""); len(list) != 2 || list[0].Status != "preparing" {
		t.Fatalf("after retire %+v", list)
	}
	// The retired room's settings still offer an archive.
	expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, `action="/r/`+slug+`/archive"`, "Un-retire")
	if w := e.post("/r/"+slug+"/unretire", e.alex, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("unretire: %d", w.Code)
	}
	b.BuildPending(context.Background(), time.Now)
	if w := e.post("/r/"+slug+"/retire", e.alex, url.Values{}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/r/"+slug {
		t.Fatalf("retire without archive: %d %s", w.Code, w.Header().Get("Location"))
	}
	if list, _ = e.st.RoomArchives(context.Background(), rm.ID, ""); len(list) != 2 {
		t.Fatalf("retire without the box made an archive: %+v", list)
	}
}
