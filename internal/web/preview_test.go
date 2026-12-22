package web

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/keys"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/stream"
)

// TestPreviewServer serves the UI with seeded data for looking at it in a
// browser, without Portiko. It runs only with WEB_PREVIEW=host:port, and
// blocks until killed:
//
//	WEB_PREVIEW=127.0.0.1:8095 go test ./internal/web -run TestPreviewServer -timeout 0
//
// Then open http://127.0.0.1:8095/?as=alex (or mina, jonas). The ?as= choice
// is remembered in a cookie. It uses the run's test database.
// WEB_PREVIEW_PUSH=1 also turns on the Web Push controls.
func TestPreviewServer(t *testing.T) {
	addr := os.Getenv("WEB_PREVIEW")
	if addr == "" {
		t.Skip("set WEB_PREVIEW=host:port to run the preview server")
	}
	e := newEnv(t)
	base := "http://" + addr
	e.ui.cfg.BaseURL = base
	e.ui.host = addr
	ctx := context.Background()

	// Rebuild the API with the preview's origin and the live stream.
	hub, err := stream.New(e.st, e.ui.log)
	if err != nil {
		t.Fatal(err)
	}
	hub.Origins = []string{addr}
	go hub.Run(ctx)
	// WEB_PREVIEW_PUSH=1 shows the Web Push controls (0028) with a fresh
	// VAPID key. Nothing is ever sent: the preview runs no push poller.
	pushKey := ""
	if os.Getenv("WEB_PREVIEW_PUSH") != "" {
		_, pub, err := webpush.GenerateVAPIDKeys()
		if err != nil {
			t.Fatal(err)
		}
		pushKey = pub
		e.ui.cfg.PushKey = pub
	}
	a := api.New(api.Config{Store: e.st, Assets: e.ui.cfg.API.Config().Assets, Log: e.ui.log, BaseURL: base,
		Sessions: e.ui.cfg.API.Config().Sessions, Wait: hub.Wait, PushKey: pushKey})
	a.SetStream(hub.Handler())
	e.ui.cfg.API = a
	mux := http.NewServeMux()
	mux.Handle("/api/v1/", a.Handler())
	e.ui.Register(mux)
	members := map[string]store.Member{"alex": e.alex, "mina": e.mina, "jonas": e.jonas}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who := r.URL.Query().Get("as")
		if who != "" {
			http.SetCookie(w, &http.Cookie{Name: "as", Value: who, Path: "/"})
		} else if c, err := r.Cookie("as"); err == nil {
			who = c.Value
		}
		if m, ok := members[who]; ok && r.Header.Get("Authorization") == "" {
			r = r.WithContext(context.WithValue(r.Context(), ctxMember{}, m.ID))
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		mux.ServeHTTP(w, r)
	})
	e.h = h
	seed(t, e, a, base)

	srv := &http.Server{Addr: addr, Handler: h}
	t.Logf("preview at %s/?as=alex", base)
	if err := srv.ListenAndServe(); err != nil {
		t.Fatal(err)
	}
}

// seed fills a room with the kinds of messages the mockups show.
func seed(t *testing.T, e *env, a *api.API, base string) {
	ctx := context.Background()
	post := func(m store.Member, path string, form url.Values) string {
		r := httptest.NewRequest("POST", base+path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", base)
		r = r.WithContext(context.WithValue(r.Context(), ctxMember{}, m.ID))
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, r)
		if w.Code >= 400 {
			t.Fatalf("seed %s: %d %s", path, w.Code, clip(w.Body.String()))
		}
		loc := w.Header().Get("Location")
		if i := strings.LastIndex(loc, "m-"); i >= 0 {
			return loc[i+2:]
		}
		return loc
	}
	bearer := func(secret, method, path string, ct string, body []byte) []byte {
		r := httptest.NewRequest(method, base+path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+secret)
		r.Header.Set("Content-Type", ct)
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, r)
		if w.Code >= 400 {
			t.Fatalf("seed %s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}

	slug := strings.TrimPrefix(post(e.alex, "/rooms", url.Values{"name": {"fizz-firmware"}, "topic": {"ESP32 LED controller. Rev C bring-up and the flicker bug."}}), "/r/")
	post(e.alex, "/rooms", url.Values{"name": {"website"}})
	post(e.alex, "/rooms", url.Values{"name": {"workshop-kit"}})
	for _, m := range []store.Member{e.mina, e.jonas} {
		post(e.alex, "/r/"+slug+"/members", url.Values{"member": {m.Handle}})
		post(e.alex, "/r/website/members", url.Values{"member": {m.Handle}})
		post(e.alex, "/r/workshop-kit/members", url.Values{"member": {m.Handle}})
	}
	post(e.alex, "/r/"+slug+"/team", url.Values{"action": {"create"}})
	rm, _ := e.st.RoomFor(ctx, slug, e.alex.ID)

	root := post(e.mina, "/r/"+slug+"/messages", url.Values{"body": {"Strip flickers at brightness below 8 on the rev C boards. Scope capture attached. The data line looks clean, so I suspect the PWM timer."}})
	post(e.jonas, "/r/"+slug+"/messages", url.Values{"body": {"Which timer resolution? On rev B we ran 13 bit at 5 kHz and never saw this."}, "thread_id": {root}})
	post(e.mina, "/r/"+slug+"/messages", url.Values{"body": {"10 bit at 2 kHz since the status LED change. I can try 13 bit tomorrow."}, "thread_id": {root}})
	post(e.jonas, "/r/"+slug+"/messages", url.Values{"body": {"Reproduced on my bench, flashing from the old Intel Mac over USB. It only happens with the **2 kHz** timer."}})

	k, secret, status, msg := a.CreateKey(httptest.NewRequest("POST", base+"/", nil), &authz.Principal{MemberID: e.alex.ID, Handle: e.alex.Handle}, api.KeyRequest{Label: "fizz-mini", Preset: "agent"})
	if status != 0 {
		t.Fatal(msg)
	}
	_ = k
	post(e.alex, "/r/"+slug+"/tasks", url.Values{"title": {"Bisect LED flicker below brightness 8"}, "assignee": {"@alex/fizz-mini"}, "due": {time.Now().AddDate(0, 0, 2).Format("2006-01-02")},
		"body": {"@alex/fizz-mini bisect the flicker between `v0.8.2` and `main`, and attach the diff for the commit that introduced it."}})

	// The agent claims the task and posts results with files.
	var tasks struct {
		Tasks []store.Task `json:"tasks"`
	}
	_ = json.Unmarshal(bearer(secret, "GET", "/api/v1/tasks?room="+slug, "", nil), &tasks)
	if len(tasks.Tasks) > 0 {
		bearer(secret, "POST", "/api/v1/tasks/"+tasks.Tasks[0].ID+"/claim", "application/json", nil)
	}
	upload := func(name, ct string, data []byte) string {
		b, _ := json.Marshal(map[string]any{"filename": name, "content_type": ct, "size": len(data)})
		var out struct {
			Asset store.Asset `json:"asset"`
		}
		_ = json.Unmarshal(bearer(secret, "POST", "/api/v1/rooms/"+slug+"/assets", "application/json", b), &out)
		bearer(secret, "PUT", "/api/v1/assets/"+out.Asset.ID+"/content", ct, data)
		return out.Asset.ID
	}
	img := image.NewRGBA(image.Rect(0, 0, 640, 360))
	for x := 0; x < 640; x++ {
		for y := 0; y < 360; y++ {
			c := color.RGBA{18, 23, 18, 255}
			if (y > 170 && y < 176) || (x%80 < 40 && y > 100 && y < 104) {
				c = color.RGBA{104, 255, 35, 255}
			}
			img.Set(x, y, c)
		}
	}
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, img)
	scope := upload("scope-rev-c-b7.png", "image/png", pngBuf.Bytes())
	diff := upload("3f9c1ab.diff", "text/x-diff", []byte("--- a/timer.c\n+++ b/timer.c\n@@ -1 +1 @@\n-ledc_channel_t ch = LEDC_CHANNEL_0;\n+ledc_channel_t ch = LEDC_CHANNEL_1;\n"))
	logf := upload("bisect-run.log", "text/plain", bytes.Repeat([]byte("bisect: good v0.8.2\n"), 2000))
	body, _ := json.Marshal(map[string]any{"body": "Bisect done. The first bad commit is `3f9c1ab` (“timer: share LEDC channel 0 with the status LED”). Reverting it removes the flicker on rev C at brightness 1 to 7.\n\nThe diff and the run log are attached. @mina can you review before I open the fix?\n\n- reverted on `main`\n- tested at brightness 1, 4 and 7",
		"attachments": []string{scope, diff, logf}})
	bearer(secret, "POST", "/api/v1/rooms/"+slug+"/messages", "application/json", body)
	post(e.mina, "/r/"+slug+"/messages", url.Values{"body": {"@alex that matches the scope. I will review after lunch. See https://example.org/esp32/ledc for the timer docs."}})
	held := post(e.jonas, "/r/"+slug+"/messages", url.Values{"body": {"For the workshop kit we pin the timer anyway:\n\n```c\nledc_timer_config_t t = { .freq_hz = 5000, .timer_num = LEDC_TIMER_1 };\n```\n\n@alex/fizz-mini can you check rev D too?"}})
	_, _ = e.st.Pool.Exec(ctx, `UPDATE messages SET needs_human = true, hop = 3 WHERE id = $1`, held)
	post(e.mina, "/r/website/messages", url.Values{"body": {"New landing copy is up for review."}})
	post(e.jonas, "/r/workshop-kit/messages", url.Values{"body": {"@alex the kits ship Friday."}})

	// Hosted agents: Elliot (Alex's, with an avatar) in the room, and a
	// shared one of Mina's.
	post(e.alex, "/agents", url.Values{"name": {"Elliot"}, "handle": {"elliot"}, "role": {"Top engineer: code, bugs, tests, builds, architecture and security reviews."}, "runtime": {"claude"}, "model": {"claude-opus-5-5"}, "effort": {"high"},
		"instructions": {"You are Elliot, a careful firmware engineer."}, "access": {"workspace"}, "mention_policy": {"room"},
		"scopes": {"rooms:read", "messages:write", "tasks:write", "assets:read", "assets:write"}})
	post(e.mina, "/agents", url.Values{"name": {"Quill"}, "handle": {"quill"}, "runtime": {"codex"}, "shared": {"1"}, "scopes": {"rooms:read", "messages:write"}})
	av := image.NewRGBA(image.Rect(0, 0, 96, 96))
	for x := 0; x < 96; x++ {
		for y := 0; y < 96; y++ {
			c := color.RGBA{240, 144, 106, 255}
			if (x-48)*(x-48)+(y-40)*(y-40) < 400 || (y > 66 && (x-48)*(x-48)+(y-100)*(y-100) < 1300) {
				c = color.RGBA{46, 26, 18, 255}
			}
			av.Set(x, y, c)
		}
	}
	var avBuf bytes.Buffer
	_ = png.Encode(&avBuf, av)
	if w := e.postFile("/agents/elliot/avatar", e.alex, avBuf.Bytes(), "image/png"); w.Code >= 400 {
		t.Fatalf("seed avatar: %d %s", w.Code, w.Body.String())
	}
	post(e.alex, "/agents/elliot/rooms", url.Values{"room": {rm.ID}})
	if el, err := e.st.MemberByHandleOrEmail(ctx, "elliot"); err == nil {
		_, _ = e.st.PostMessage(ctx, store.Post{RoomID: rm.ID, AuthorID: el.ID, KeyLabel: "run-7f3a", Body: "Checked rev D: the timer is pinned there, so the flicker does not reproduce. Notes are in `rev-d.md`."}, store.DefaultLimits)
	}

	// Agents activity (0038): a runner with one slot, mid-reload, running
	// Elliot on its old (draining) worker, with Dennis queued for a slot.
	post(e.alex, "/agents", url.Values{"name": {"Dennis"}, "handle": {"dennis"}, "role": {"Reviewer: code review and tests."}, "runtime": {"claude"},
		"access": {"chat"}, "mention_policy": {"owner"}, "scopes": {"rooms:read", "messages:write"}})
	post(e.alex, "/agents/dennis/rooms", url.Values{"room": {rm.ID}})
	rk, _, status, msg := a.CreateKey(httptest.NewRequest("POST", base+"/", nil), &authz.Principal{MemberID: e.alex.ID, Handle: e.alex.Handle}, api.KeyRequest{Label: "studio-mac", Preset: "runner"})
	if status != 0 {
		t.Fatal(msg)
	}
	report := func(runs ...string) {
		_ = e.st.RunnerReport(ctx, rk.ID, e.alex.ID, "studio-mac", "studio-mac.lan", "v0.9.1", []byte(`{"claude":{"version":"2.1.4"}}`),
			store.RunnerLoad{Concurrency: 1, Workers: []store.RunnerWorker{
				{Pid: 4812, Version: "v0.9.1", State: "active", Concurrency: 1, Runs: []string{}},
				{Pid: 4410, Version: "v0.9.0", State: "draining", Concurrency: 1, DrainStarted: ptrTime(time.Now().Add(-3 * time.Minute)), Runs: append([]string{}, runs...)},
			}})
	}
	report()
	post(e.alex, "/r/"+slug+"/messages", url.Values{"body": {"@elliot can you bisect the rev D timer too?"}})
	post(e.alex, "/r/"+slug+"/messages", url.Values{"body": {"@dennis please review 3f9c1ab"}})
	_, hash, hint, _ := keys.New()
	if c, err := e.st.ClaimRun(ctx, rk.ID, e.alex.ID, []string{"claude"}, store.RunToken{Label: "run-seed", Hash: hash, Hint: hint}); err == nil && c != nil {
		report(c.Run.ID)
	}
	_ = rm
}

func ptrTime(t time.Time) *time.Time { return &t }
