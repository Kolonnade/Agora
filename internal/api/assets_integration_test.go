package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	_ "image/jpeg"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

func TestAssetUploadEnforcement(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "General", blake)
	a := e.As(alex)
	p := "/api/v1/rooms/" + rm.Slug + "/assets"

	// Declaring the upload.
	for _, body := range []map[string]any{
		{"filename": "", "content_type": "text/plain", "size": 3},
		{"filename": "a.txt", "content_type": "", "size": 3},
		{"filename": "a.txt", "content_type": "plain", "size": 3},
		{"filename": "a.txt", "content_type": "text/", "size": 3},
		{"filename": "a.txt", "content_type": "text/plain", "size": 0},
		{"filename": "a.txt", "content_type": "text/plain"},
	} {
		if r := a.Do("POST", p, body); r.Status != http.StatusBadRequest {
			t.Errorf("%v: %d %s", body, r.Status, r.Body)
		}
	}

	data := []byte("# Report\n\nhello\n")
	id := a.StartUpload(rm.Slug, "../../etc/report.md", "Text/Markdown; charset=UTF-8", int64(len(data)))
	put := func(c *tu.Client, id, ct string, b []byte) *tu.Resp {
		return c.DoHeader("PUT", "/api/v1/assets/"+id+"/content", b, http.Header{"Content-Type": {ct}})
	}
	// Wrong Content-Type: refused, upload stays pending for a retry.
	put(a, id, "text/plain", data).Expect(t, http.StatusBadRequest)
	put(a, id, "", data).Expect(t, http.StatusBadRequest)
	// Only the uploader may send the bytes.
	put(e.As(blake), id, "text/markdown", data).Expect(t, http.StatusNotFound)
	// Not ready yet: not listed, not downloadable.
	a.Do("GET", "/api/v1/assets/"+id, nil).Expect(t, http.StatusNotFound)
	// Parameters may differ; the base type must match.
	var done struct {
		Asset   store.Asset `json:"asset"`
		Warning string      `json:"warning"`
	}
	put(a, id, "text/markdown", data).Expect(t, http.StatusOK).JSON(t, &done)
	sum := sha256.Sum256(data)
	as := done.Asset
	if as.Status != "ready" || as.Kind != "file" || as.Size != int64(len(data)) || as.SHA256 != hex.EncodeToString(sum[:]) ||
		as.Filename != "report.md" || as.ContentType != "text/markdown; charset=UTF-8" || as.SniffedType != "text/plain" || done.Warning != "" {
		t.Fatalf("asset %+v warning %q", as, done.Warning)
	}
	// Once ready, cannot be uploaded again.
	put(a, id, "text/markdown", data).Expect(t, http.StatusConflict)

	// Wrong size (Content-Length disagrees) is refused and the upload dropped.
	id2 := a.StartUpload(rm.Slug, "b.txt", "text/plain", 10)
	put(a, id2, "text/plain", []byte("short")).Expect(t, http.StatusBadRequest)
	// Wrong size without a Content-Length (streamed) is caught after reading.
	id3 := a.StartUpload(rm.Slug, "c.txt", "text/plain", 10)
	a.DoHeader("PUT", "/api/v1/assets/"+id3+"/content", io.MultiReader(strings.NewReader("way too long for ten")), http.Header{"Content-Type": {"text/plain"}}).Expect(t, http.StatusBadRequest)
	var n int
	_ = e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM assets WHERE id = $1`, id3).Scan(&n)
	if n != 0 {
		t.Fatal("failed upload left its row")
	}

	// Declared image, non-image bytes: 422, nothing kept.
	id4 := a.StartUpload(rm.Slug, "evil.png", "image/png", int64(len("<html><script>alert(1)</script></html>")))
	r := put(a, id4, "image/png", []byte("<html><script>alert(1)</script></html>"))
	if r.Status != http.StatusUnprocessableEntity || r.ErrCode() != "type_mismatch" {
		t.Fatalf("non-image as png: %d %s", r.Status, r.Body)
	}
	if _, err := e.Store.Asset(context.Background(), id4); err == nil {
		t.Fatal("rejected image row kept")
	}
	// Other mismatches are recorded and warned about.
	pdfLike := []byte("%PDF-1.4 not really json")
	var w struct {
		Asset   store.Asset `json:"asset"`
		Warning string      `json:"warning"`
	}
	id5 := a.StartUpload(rm.Slug, "x.json", "application/json", int64(len(pdfLike)))
	put(a, id5, "application/json", pdfLike).Expect(t, http.StatusOK).JSON(t, &w)
	if w.Asset.SniffedType != "application/pdf" || w.Warning == "" {
		t.Fatalf("mismatch not recorded: %+v %q", w.Asset, w.Warning)
	}

	// The list shows ready files only, with the room's usage.
	var list struct {
		Assets      []store.Asset `json:"assets"`
		BytesUsed   int64         `json:"bytes_used"`
		BytesBudget int64         `json:"bytes_budget"`
	}
	a.Do("GET", p, nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Assets) != 2 || list.BytesUsed != int64(len(data)+len(pdfLike)) || list.BytesBudget != 10<<30 {
		t.Fatalf("list %+v", list)
	}
}

func TestAssetImagesAndDownloadHeaders(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	rm := e.Room(alex, "General")
	a := e.As(alex)

	png := tu.PNG(t, 640, 480)
	img := a.Upload(rm.Slug, "photo.png", "image/png", png)
	if img.Kind != "image" || img.SniffedType != "image/png" || img.Width == nil || *img.Width != 640 {
		t.Fatalf("image %+v", img)
	}
	names := map[string]store.Variant{}
	for _, v := range img.Variants {
		names[v.Name] = v
	}
	if _, ok := names["thumb"]; !ok {
		t.Fatalf("variants %+v", img.Variants)
	}
	if _, ok := names["display"]; !ok {
		t.Fatalf("variants %+v", img.Variants)
	}
	if _, ok := names["original"]; ok {
		t.Fatal("unserved variant stored")
	}
	jpg := a.Upload(rm.Slug, "photo.jpg", "image/jpeg", tu.JPEG(t, 100, 50))
	if jpg.Kind != "image" || len(jpg.Variants) == 0 {
		t.Fatalf("jpeg %+v", jpg)
	}

	// Original: exact bytes, inline, hardened headers.
	r := a.Do("GET", "/api/v1/assets/"+img.ID+"/content", nil).Expect(t, http.StatusOK)
	if !bytes.Equal(r.Body, png) {
		t.Fatal("original bytes changed")
	}
	h := r.Header
	if h.Get("Content-Type") != "image/png" || !strings.HasPrefix(h.Get("Content-Disposition"), "inline") ||
		h.Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(h.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("image headers %v", h)
	}
	// ?download= forces an attachment; ETag gives 304.
	r = a.Do("GET", "/api/v1/assets/"+img.ID+"/content?download=1", nil).Expect(t, http.StatusOK)
	if !strings.HasPrefix(r.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("download disposition %q", r.Header.Get("Content-Disposition"))
	}
	a.DoHeader("GET", "/api/v1/assets/"+img.ID+"/content", nil, http.Header{"If-None-Match": {r.Header.Get("ETag")}}).Expect(t, http.StatusNotModified)

	// Variants are re-encoded images, served inline.
	r = a.Do("GET", "/api/v1/assets/"+img.ID+"/content/thumb", nil).Expect(t, http.StatusOK)
	cfg, format, err := image.DecodeConfig(bytes.NewReader(r.Body))
	if err != nil || format != "jpeg" || cfg.Width > 480 || r.Header.Get("Content-Type") != "image/jpeg" ||
		!strings.HasPrefix(r.Header.Get("Content-Disposition"), "inline") {
		t.Fatalf("thumb: %v %s %+v %v", err, format, cfg, r.Header)
	}
	a.Do("GET", "/api/v1/assets/"+img.ID+"/content/original", nil).Expect(t, http.StatusNotFound)
	a.Do("GET", "/api/v1/assets/"+img.ID+"/content/huge", nil).Expect(t, http.StatusNotFound)

	// Non-images, SVG and HTML are always attachments, with nosniff and a
	// sandbox CSP, and their stored content type.
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	html := []byte(`<!doctype html><html><body><script>alert(1)</script></body></html>`)
	for _, f := range []struct {
		name, ct string
		data     []byte
	}{
		{"x.svg", "image/svg+xml", svg},
		{"x.html", "text/html", html},
		{"x.md", "text/markdown", []byte("# hi")},
		{"x.zip", "application/zip", []byte("PK\x03\x04rest")},
	} {
		as := a.Upload(rm.Slug, f.name, f.ct, f.data)
		if as.Kind != "file" {
			t.Errorf("%s kind %s", f.name, as.Kind)
		}
		r := a.Do("GET", "/api/v1/assets/"+as.ID+"/content", nil).Expect(t, http.StatusOK)
		h := r.Header
		if !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") || h.Get("X-Content-Type-Options") != "nosniff" ||
			!strings.HasPrefix(h.Get("Content-Security-Policy"), "sandbox") || h.Get("Content-Type") != f.ct || !bytes.Equal(r.Body, f.data) {
			t.Errorf("%s headers %v", f.name, h)
		}
		if !strings.Contains(h.Get("Content-Disposition"), f.name) {
			t.Errorf("%s disposition %q", f.name, h.Get("Content-Disposition"))
		}
		a.Do("GET", "/api/v1/assets/"+as.ID+"/content/thumb", nil).Expect(t, http.StatusNotFound)
	}
	// A declared image that Poikile cannot decode is kept as a plain file,
	// never inline.
	broken := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 64)...)
	bad := a.Upload(rm.Slug, "broken.png", "image/png", broken)
	if bad.Kind != "file" || len(bad.Variants) != 0 {
		t.Fatalf("broken image %+v", bad)
	}
	r = a.Do("GET", "/api/v1/assets/"+bad.ID+"/content", nil).Expect(t, http.StatusOK)
	if !strings.HasPrefix(r.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("broken image disposition %q", r.Header.Get("Content-Disposition"))
	}
	// Metadata.
	var meta struct {
		Asset    store.Asset `json:"asset"`
		Download string      `json:"download"`
	}
	a.Do("GET", "/api/v1/assets/"+img.ID, nil).Expect(t, http.StatusOK).JSON(t, &meta)
	if meta.Download != "/api/v1/assets/"+img.ID+"/content" || meta.Asset.ID != img.ID {
		t.Fatalf("meta %+v", meta)
	}
}

func TestAssetDelete(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake, casey := e.Member("alex"), e.Member("blake"), e.Member("casey")
	rm := e.Room(alex, "General", blake, casey)
	bkt := mustBucket(t, e, rm.ID, alex.ID)
	b := e.As(blake)
	img := b.Upload(rm.Slug, "p.png", "image/png", tu.PNG(t, 64, 64))
	txt := b.Upload(rm.Slug, "t.txt", "text/plain", []byte("text"))
	var before struct {
		Room store.Room `json:"room"`
	}
	b.Do("GET", "/api/v1/rooms/"+rm.Slug, nil).Expect(t, http.StatusOK).JSON(t, &before)

	// Another member may not; the uploader and the room owner may.
	e.As(casey).Do("DELETE", "/api/v1/assets/"+txt.ID, nil).Expect(t, http.StatusForbidden)
	_, ck := e.AgentKey(casey, "bot")
	e.Bearer(ck).Do("DELETE", "/api/v1/assets/"+txt.ID, nil).Expect(t, http.StatusForbidden)
	_, bk := e.AgentKey(blake, "bot")
	e.Bearer(bk).Do("DELETE", "/api/v1/assets/"+txt.ID, nil).Expect(t, http.StatusNoContent)
	e.As(alex).Do("DELETE", "/api/v1/assets/"+img.ID, nil).Expect(t, http.StatusNoContent)
	e.As(alex).Do("DELETE", "/api/v1/assets/"+img.ID, nil).Expect(t, http.StatusNotFound)

	// Objects (and variants) are gone, and the bytes are refunded.
	ctx := context.Background()
	for _, key := range []string{txt.ID, img.ID, img.ID + "/thumb", img.ID + "/display"} {
		if _, _, err := e.Provider.Get(ctx, bkt, key); err == nil {
			t.Errorf("object %s still stored", key)
		}
	}
	var after struct {
		Room store.Room `json:"room"`
	}
	b.Do("GET", "/api/v1/rooms/"+rm.Slug, nil).Expect(t, http.StatusOK).JSON(t, &after)
	if before.Room.BytesUsed == 0 || after.Room.BytesUsed != 0 {
		t.Fatalf("bytes used %d -> %d", before.Room.BytesUsed, after.Room.BytesUsed)
	}
}

func TestAssetLimits(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{MaxFileBytes: 100, RoomBudget: 250})
	alex := e.Member("alex")
	rm := e.Room(alex, "General")
	a := e.As(alex)
	p := "/api/v1/rooms/" + rm.Slug + "/assets"
	r := a.Do("POST", p, map[string]any{"filename": "big", "content_type": "text/plain", "size": 101})
	if r.Status != http.StatusRequestEntityTooLarge || r.ErrCode() != "too_large" {
		t.Fatalf("max file: %d %s", r.Status, r.Body)
	}
	a.Upload(rm.Slug, "1.txt", "text/plain", bytes.Repeat([]byte("a"), 100))
	a.Upload(rm.Slug, "2.txt", "text/plain", bytes.Repeat([]byte("b"), 100))
	r = a.Do("POST", p, map[string]any{"filename": "3", "content_type": "text/plain", "size": 51})
	if r.Status != http.StatusRequestEntityTooLarge || r.ErrCode() != "room_full" {
		t.Fatalf("room budget at start: %d %s", r.Status, r.Body)
	}
	// Two uploads started while there was space: the second to finish is
	// refused by the budget check at completion, and leaves nothing behind.
	id1 := a.StartUpload(rm.Slug, "4.txt", "text/plain", 40)
	id2 := a.StartUpload(rm.Slug, "5.txt", "text/plain", 40)
	a.DoHeader("PUT", "/api/v1/assets/"+id1+"/content", bytes.Repeat([]byte("c"), 40), http.Header{"Content-Type": {"text/plain"}}).Expect(t, http.StatusOK)
	r = a.DoHeader("PUT", "/api/v1/assets/"+id2+"/content", bytes.Repeat([]byte("d"), 40), http.Header{"Content-Type": {"text/plain"}})
	if r.Status != http.StatusRequestEntityTooLarge || r.ErrCode() != "room_full" {
		t.Fatalf("budget at completion: %d %s", r.Status, r.Body)
	}
	var used int64
	_ = e.Pool.QueryRow(context.Background(), `SELECT bytes_used FROM rooms WHERE id = $1`, rm.ID).Scan(&used)
	if used != 240 {
		t.Fatalf("bytes_used %d, want 240", used)
	}
	if _, _, err := e.Provider.Get(context.Background(), mustBucket(t, e, rm.ID, alex.ID), id2); err == nil {
		t.Fatal("refused upload's object kept")
	}
	_ = api.MaxBody
}

func TestDailyUploadLimit(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{MaxFileBytes: 1000, DailyUpload: 2500})
	alex := e.Member("alex")
	rm := e.Room(alex, "Uploads")
	a := e.As(alex)
	a.Do("POST", "/api/v1/rooms/"+rm.Slug+"/assets", map[string]any{"filename": "big.bin", "content_type": "application/octet-stream", "size": 1001}).
		Expect(t, http.StatusRequestEntityTooLarge)
	a.Upload(rm.Slug, "a.bin", "application/octet-stream", make([]byte, 1000))
	a.Upload(rm.Slug, "b.bin", "application/octet-stream", make([]byte, 1000))
	r := a.Do("POST", "/api/v1/rooms/"+rm.Slug+"/assets", map[string]any{"filename": "c.bin", "content_type": "application/octet-stream", "size": 600}).
		Expect(t, http.StatusRequestEntityTooLarge)
	if r.ErrCode() != "daily_limit" {
		t.Fatalf("code %q", r.ErrCode())
	}
	a.Upload(rm.Slug, "d.bin", "application/octet-stream", make([]byte, 500))
	// Another room has its own allowance.
	other := e.Room(alex, "Other")
	a.Upload(other.Slug, "e.bin", "application/octet-stream", make([]byte, 1000))
}
