package api_test

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// A photo or recording in a public room comes without its location; members
// get the file as uploaded (0242).
func TestPublicPhotosHaveNoLocation(t *testing.T) {
	f := newPublicFixture(t, tu.Options{})
	const place = "GPS37.7749-122.4194"
	var pic bytes.Buffer
	if err := jpeg.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 80, 60)), nil); err != nil {
		t.Fatal(err)
	}
	xmp := "http://ns.adobe.com/xap/1.0/\x00" + place
	photo := append([]byte("\xff\xd8\xff\xe1"+string(binary.BigEndian.AppendUint16(nil, uint16(len(xmp)+2)))+xmp), pic.Bytes()[2:]...)
	box := func(typ, p string) string {
		return string(binary.BigEndian.AppendUint32(nil, uint32(len(p)+8))) + typ + p
	}
	audio := []byte(box("ftyp", "M4A ") + box("mdat", "sound") + box("moov", box("udta", place)))
	heic := []byte(box("ftyp", "heic") + place)
	a := f.e.As(f.alex)
	files := map[string]store.Asset{
		"photo": a.Upload(f.open.Slug, "beach.jpg", "image/jpeg", photo),
		"audio": a.Upload(f.open.Slug, "memo.m4a", "audio/mp4", audio),
		"heic":  a.Upload(f.open.Slug, "beach.heic", "image/heic", heic),
	}
	f.publish(t)
	anon := f.e.Anon()
	for name, want := range map[string]int{"photo": http.StatusOK, "audio": http.StatusOK, "heic": http.StatusNotFound} {
		url := "/assets/" + files[name].ID + "/content"
		r := anon.Do("GET", "/api/v1/public"+url, nil).Expect(t, want)
		if bytes.Contains(r.Body, []byte("37.7749")) {
			t.Errorf("%s: the place is public", name)
		}
		if name == "photo" {
			if m, err := jpeg.Decode(bytes.NewReader(r.Body)); err != nil || m.Bounds().Dx() != 80 {
				t.Errorf("the photo doesn't open: %v", err)
			}
			if ct := r.Header.Get("Content-Type"); ct != "image/jpeg" {
				t.Errorf("type %q", ct)
			}
			anon.Do("GET", "/api/v1/public"+url+"/display", nil).Expect(t, http.StatusOK)
		}
		if name == "audio" && len(r.Body) != len(audio) {
			t.Errorf("the recording has %d bytes, not %d", len(r.Body), len(audio))
		}
		if name == "heic" && (r.ErrCode() != "not_public" || strings.Contains(r.Header.Get("Content-Type"), "image")) {
			t.Errorf("heic: %s %s", r.Header.Get("Content-Type"), r.Body)
		}
		if got := a.Do("GET", "/api/v1"+url, nil).Expect(t, http.StatusOK); !bytes.Contains(got.Body, []byte("37.7749")) {
			t.Errorf("%s: a member doesn't get the file as uploaded", name)
		}
	}
	if r := anon.Do("GET", "/api/v1/public/assets/"+f.openFile.ID+"/content", nil).Expect(t, http.StatusOK); string(r.Body) != "open launch notes" {
		t.Errorf("another file changed: %q", r.Body)
	}
}

// Members see each other's names, not their addresses (0243).
func TestMemberEmailsAreForTheOwner(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	owner, bob := e.Member("olga"), e.Member("bob")
	rm := e.Room(owner, "studio", bob)
	emails := func(c *tu.Client) (out map[string]string) {
		t.Helper()
		var l struct {
			Members []store.RoomMember `json:"members"`
		}
		c.Do("GET", "/api/v1/rooms/"+rm.Slug+"/members", nil).Expect(t, http.StatusOK).JSON(t, &l)
		out = map[string]string{}
		for _, m := range l.Members {
			out[m.Handle] = m.Email
		}
		return out
	}
	if m := emails(e.As(owner)); m["bob"] == "" || m["olga"] == "" {
		t.Errorf("the owner sees %v", m)
	}
	if m := emails(e.As(bob)); m["olga"] != "" || m["bob"] == "" {
		t.Errorf("a member sees %v", m)
	}
	bob.IsAdmin = true
	if _, err := e.Store.Pool.Exec(t.Context(), `UPDATE members SET is_admin = true WHERE id = $1`, bob.ID); err != nil {
		t.Fatal(err)
	}
	if m := emails(e.As(bob)); m["olga"] == "" {
		t.Errorf("an admin sees %v", m)
	}
}
