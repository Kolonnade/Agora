package runner

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/Kolonnade/Karyatid/detect"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"

	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Karyatid/cli"
)

// A fake OpenRouter key, shaped like a real one so the redaction patterns
// would catch it too. Tests never read a real key or a real auth.json.
const fakeORKey = "sk-or-v1-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x++ {
		for y := 0; y < h; y++ {
			img.Set(x, y, color.RGBA{uint8(x * 7), uint8(y * 5), 200, 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func dataURL(b []byte) string { return "data:image/png;base64," + base64.StdEncoding.EncodeToString(b) }

// fakeOpenRouter is just enough of OpenRouter's chat completions.
type fakeOpenRouter struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []map[string]any
	auths  []string
	// answer writes the response to one request (n counts from 0).
	answer func(w http.ResponseWriter, n int)
}

func newFakeOpenRouter(t *testing.T, answer func(w http.ResponseWriter, n int)) *fakeOpenRouter {
	f := &fakeOpenRouter{answer: answer}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		f.mu.Lock()
		n := len(f.bodies)
		f.bodies = append(f.bodies, body)
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.mu.Unlock()
		f.answer(w, n)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeOpenRouter) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.bodies) }

// imagesAnswer answers with these images, some text and a cost.
func imagesAnswer(text string, cost float64, imgs ...[]byte) func(w http.ResponseWriter, n int) {
	return func(w http.ResponseWriter, n int) {
		var list []map[string]any
		for _, b := range imgs {
			list = append(list, map[string]any{"type": "image_url", "image_url": map[string]any{"url": dataURL(b)}})
		}
		writeJSON(w, 200, map[string]any{
			"id": "gen-1", "model": "google/gemini-3.1-flash-image-preview",
			"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": text, "images": list}}},
			"usage":   map[string]any{"prompt_tokens": 12, "completion_tokens": 1290, "total_tokens": 1302, "cost": cost},
		})
	}
}

// imageSetup is a runner with a fake Agora, a fake OpenRouter, an agent
// with an image model and a run whose outbox and files folder are temp
// directories. The key is in the runner's environment unless noKey.
type imageSetup struct {
	*setup
	or     *fakeOpenRouter
	run    *Run
	outbox string
	files  string
	logs   *strings.Builder
}

func newImageSetup(t *testing.T, answer func(w http.ResponseWriter, n int), noKey bool) *imageSetup {
	t.Helper()
	s := &imageSetup{setup: newSetup(t, cli.Claude, `true`), or: newFakeOpenRouter(t, answer), outbox: t.TempDir(), files: t.TempDir(), logs: &strings.Builder{}}
	var mu sync.Mutex
	logf := testLogf(t)
	s.r.Logf = func(format string, args ...any) {
		mu.Lock()
		s.logs.WriteString(strings.TrimSpace(fmt.Sprintf(format, args...)) + "\n")
		mu.Unlock()
		logf(format, args...)
	}
	s.r.OpenRouterURL = s.or.URL + "/api/v1"
	s.r.OpenCodeAuth = filepath.Join(t.TempDir(), "no-auth.json") // never the real one
	if !noKey {
		s.r.Environ = append(s.r.Environ, "OPENROUTER_API_KEY="+fakeORKey)
	}
	s.run = sampleRun()
	s.run.Agent.ImageModel = "openrouter/google/gemini-3.1-flash-image-preview"
	s.run.ws = &Workspace{Dir: s.outbox, Scratch: s.outbox, Outbox: s.outbox}
	root, err := os.OpenRoot(s.files)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	s.run.filesDir, s.run.filesRoot = s.files, root
	return s
}

// call serves the run's MCP tools and calls generate_image.
func (s *imageSetup) call(t *testing.T, args map[string]any) (string, bool) {
	t.Helper()
	lm, err := s.r.serveMCP(context.Background(), s.run, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lm.Close()
	cs, err := connectLocal(t, lm.URL, lm.secret)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	return callText(t, cs, "generate_image", args)
}

// noKeyAnywhere checks the key reached nothing but OpenRouter: not the
// tool's answer, not Agora, not the log, not the files the agent can read.
func (s *imageSetup) noKeyAnywhere(t *testing.T, out string) {
	t.Helper()
	if strings.Contains(out, fakeORKey) || strings.Contains(out, "sk-or-v1-") {
		t.Errorf("the key is in the tool's answer: %s", out)
	}
	if strings.Contains(s.logs.String(), fakeORKey) {
		t.Errorf("the key is in the log:\n%s", s.logs.String())
	}
	for _, rq := range s.f.requests() {
		b, _ := json.Marshal(rq)
		if strings.Contains(string(b), fakeORKey) {
			t.Errorf("the key was sent to Agora: %s", b)
		}
	}
	for _, dir := range []string{s.outbox, s.files} {
		_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
			if err == nil && fi.Mode().IsRegular() {
				if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(fakeORKey)) {
					t.Errorf("the key is in %s", p)
				}
			}
			return nil
		})
	}
}

func files(t *testing.T, dir string) []string {
	t.Helper()
	ents, _ := os.ReadDir(dir)
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// Two images, one per OpenRouter call, saved in the outbox as PNGs with
// their sizes and the summed cost; the request is chat completions with
// modalities image and text, the image model and the size's aspect ratio.
func TestGenerateImageTwoImages(t *testing.T) {
	a, b := testPNG(t, 32, 18), testPNG(t, 64, 36)
	s := newImageSetup(t, func(w http.ResponseWriter, n int) {
		imagesAnswer("Here is your flyer.", 0.039, [][]byte{a, b}[n%2])(w, n)
	}, false)
	out, isErr := s.call(t, map[string]any{"prompt": "A flyer for the hackathon, bold title HACK NIGHT", "count": 2, "size": "1920x1080", "name": "Hack Night Flyer!"})
	if isErr {
		t.Fatal(out)
	}
	var res imageResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if len(res.Images) != 2 || res.Images[0].File != "hack-night-flyer-1.png" || res.Images[1].File != "hack-night-flyer-2.png" {
		t.Fatalf("images %+v", res.Images)
	}
	for i, want := range [][]byte{a, b} {
		g := res.Images[i]
		got, err := os.ReadFile(g.Path)
		if err != nil || !bytes.Equal(got, want) || g.Bytes != int64(len(want)) || g.ContentType != "image/png" || filepath.Dir(g.Path) != s.outbox {
			t.Errorf("image %d: %+v (%v)", i, g, err)
		}
		if fi, _ := os.Stat(g.Path); fi == nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("image %d mode %v", i, fi)
		}
	}
	if res.CostUSD == nil || *res.CostUSD < 0.0779 || *res.CostUSD > 0.0781 || res.Usage == nil || res.Usage.CompletionTokens != 2580 {
		t.Errorf("cost %v usage %+v", res.CostUSD, res.Usage)
	}
	if res.Model != "openrouter/google/gemini-3.1-flash-image-preview" || !strings.Contains(res.Note, "outbox") || !strings.Contains(res.Text, "Here is your flyer.") {
		t.Errorf("result %+v", res)
	}
	if s.or.count() != 2 {
		t.Fatalf("%d OpenRouter calls", s.or.count())
	}
	body := s.or.bodies[0]
	mods, _ := json.Marshal(body["modalities"])
	cfg, _ := body["image_config"].(map[string]any)
	if body["model"] != "google/gemini-3.1-flash-image-preview" || string(mods) != `["image","text"]` || cfg["aspect_ratio"] != "16:9" {
		t.Errorf("request %v", body)
	}
	msgs, _ := body["messages"].([]any)
	if m, _ := msgs[0].(map[string]any); m["content"] != "A flyer for the hackathon, bold title HACK NIGHT" {
		t.Errorf("messages %v", msgs)
	}
	if s.or.auths[0] != "Bearer "+fakeORKey {
		t.Errorf("OpenRouter got Authorization %q", s.or.auths[0])
	}
	s.noKeyAnywhere(t, out)
	if !strings.Contains(s.logs.String(), "generate_image with openrouter/google/gemini-3.1-flash-image-preview: 2 image(s)") ||
		!strings.Contains(s.logs.String(), "key from OPENROUTER_API_KEY") {
		t.Errorf("log:\n%s", s.logs.String())
	}
	// A second call never replaces the first's files.
	if out, isErr := s.call(t, map[string]any{"prompt": "again", "name": "hack-night-flyer-1"}); isErr || !strings.Contains(out, "hack-night-flyer-1-v2.png") {
		t.Errorf("second call: %s", out)
	}
}

// One answer with two images makes one call; with room, each image is
// uploaded there (for a message or an artifact's asset entry), saved in
// the files folder, not the outbox.
func TestGenerateImageToRoom(t *testing.T) {
	a, b := testPNG(t, 20, 20), testPNG(t, 30, 30)
	s := newImageSetup(t, imagesAnswer("", 0.02, a, b), false)
	out, isErr := s.call(t, map[string]any{"prompt": "two logos", "count": 2, "room": "#studio", "name": "logo"})
	if isErr {
		t.Fatal(out)
	}
	var res imageResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if s.or.count() != 1 || len(res.Images) != 2 {
		t.Fatalf("%d calls, %+v", s.or.count(), res.Images)
	}
	for i, g := range res.Images {
		if g.AssetID != "as-"+g.File || filepath.Dir(g.Path) != s.files {
			t.Errorf("image %d %+v", i, g)
		}
	}
	if len(files(t, s.outbox)) != 0 {
		t.Errorf("outbox %v", files(t, s.outbox))
	}
	var uploads []string
	for _, rq := range s.f.requests() {
		if rq.Method == "POST" && rq.Path == "/api/v1/rooms/studio/assets" {
			uploads = append(uploads, rq.Body["filename"].(string)+" "+rq.Body["content_type"].(string))
			if rq.Auth != "Bearer "+s.run.Token {
				t.Errorf("uploaded with %q, not the run token", rq.Auth)
			}
		}
	}
	if strings.Join(uploads, ",") != "logo-1.png image/png,logo-2.png image/png" {
		t.Errorf("uploads %v", uploads)
	}
	if !strings.Contains(res.Note, `"asset": "<asset_id>"`) {
		t.Errorf("note %q", res.Note)
	}
	s.noKeyAnywhere(t, out)

	// A run without a files folder: the uploaded copy goes to outbox/sent,
	// so it isn't attached to the reply as well.
	s.run.filesDir = ""
	out, isErr = s.call(t, map[string]any{"prompt": "one logo", "room": "studio", "name": "solo"})
	if isErr {
		t.Fatal(out)
	}
	ob, err := openOutbox(s.outbox)
	if err != nil {
		t.Fatal(err)
	}
	defer ob.Close()
	if got := listFiles(ob, time.Time{}); len(got) != 0 {
		t.Errorf("attachable %v", got)
	}
	if _, err := os.Stat(filepath.Join(s.outbox, "sent", "solo.png")); err != nil {
		t.Errorf("sent copy: %v (%s)", err, out)
	}
}

// No key on the runner: a plain message telling the agent to ask its
// owner, and no call to OpenRouter.
func TestGenerateImageNoKey(t *testing.T) {
	s := newImageSetup(t, imagesAnswer("", 0, testPNG(t, 8, 8)), true)
	out, isErr := s.call(t, map[string]any{"prompt": "a cat"})
	if !isErr || !strings.Contains(out, "has no OpenRouter key") || !strings.Contains(out, "OPENROUTER_API_KEY") ||
		!strings.Contains(out, "opencode auth login") || !strings.Contains(out, "Don't write a script") {
		t.Fatalf("%v %s", isErr, out)
	}
	if s.or.count() != 0 || len(files(t, s.outbox)) != 0 {
		t.Errorf("%d calls, outbox %v", s.or.count(), files(t, s.outbox))
	}
}

// An agent without an image model is not offered generate_image; asked
// anyway (an old session), it says to ask the owner.
func TestGenerateImageNoImageModel(t *testing.T) {
	s := newImageSetup(t, imagesAnswer("", 0, testPNG(t, 8, 8)), false)
	s.run.Agent.ImageModel = ""
	lm, err := s.r.serveMCP(context.Background(), s.run, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lm.Close()
	cs, err := connectLocal(t, lm.URL, lm.secret)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range tools.Tools {
		if tl.Name == "generate_image" {
			t.Fatal("generate_image is offered to an agent with no image model")
		}
	}
	if _, err := s.r.generateImage(context.Background(), s.run, generateImageIn{Prompt: "x"}); err == nil || !strings.Contains(err.Error(), "no image model") || !strings.Contains(err.Error(), "Ask your owner") {
		t.Errorf("err %v", err)
	}
	// With one, it is offered, with its guidance.
	s.run.Agent.ImageModel = "openrouter/google/gemini-3.1-flash-image-preview"
	lm2, _ := s.r.serveMCP(context.Background(), s.run, nil)
	defer lm2.Close()
	cs2, _ := connectLocal(t, lm2.URL, lm2.secret)
	defer cs2.Close()
	tools, _ = cs2.ListTools(context.Background(), nil)
	var desc string
	for _, tl := range tools.Tools {
		if tl.Name == "generate_image" {
			desc = tl.Description
		}
	}
	if !strings.Contains(desc, "never write a script") || !strings.Contains(desc, `"asset": "<asset_id>"`) {
		t.Errorf("description %q", desc)
	}
	if p := BuildPrompt(s.run, 0); !strings.Contains(p.System, "generate_image (your image model is openrouter/google/gemini-3.1-flash-image-preview)") {
		t.Error("the prompt doesn't mention generate_image")
	}
}

// OpenRouter refusing: each status says what to do, and the key never
// shows, even when OpenRouter's message quotes it.
func TestGenerateImageRefused(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   string
	}{
		{400, "OpenRouter refused the request (400: bad prompt for key [redacted])"},
		{401, "OpenRouter refused the runner's key (401"},
		{402, "out of credits (402"},
		{404, "doesn't know your image model (404"},
		{429, "rate-limiting"},
		{502, "OpenRouter failed (502"},
	} {
		s := newImageSetup(t, func(w http.ResponseWriter, n int) {
			writeJSON(w, tc.status, map[string]any{"error": map[string]any{"code": tc.status, "message": "bad prompt for key " + fakeORKey}})
		}, false)
		out, isErr := s.call(t, map[string]any{"prompt": "something"})
		if !isErr || !strings.Contains(out, tc.want) {
			t.Errorf("%d: %v %s", tc.status, isErr, out)
		}
		s.noKeyAnywhere(t, out)
		if len(files(t, s.outbox)) != 0 {
			t.Errorf("%d: outbox %v", tc.status, files(t, s.outbox))
		}
	}
	// A 200 with no image: the model's refusal is passed on.
	s := newImageSetup(t, imagesAnswer("I can't make that image.", 0.001), false)
	out, isErr := s.call(t, map[string]any{"prompt": "something"})
	if !isErr || !strings.Contains(out, "The model made no image; it said: I can't make that image.") || !strings.Contains(out, "Rephrase") {
		t.Errorf("%v %s", isErr, out)
	}
}

// Limits: count, the size of the images, the size of the answer, and the
// time OpenRouter takes.
func TestGenerateImageLimits(t *testing.T) {
	big := testPNG(t, 200, 200)
	s := newImageSetup(t, imagesAnswer("", 0.01, big), false)
	if out, isErr := s.call(t, map[string]any{"prompt": "x", "count": 5}); !isErr || !strings.Contains(out, "count must be 1 to 4") {
		t.Errorf("count 5: %s", out)
	}
	if out, isErr := s.call(t, map[string]any{"prompt": "x", "size": "7:3"}); !isErr || !strings.Contains(out, "size must be") {
		t.Errorf("size: %s", out)
	}
	if out, isErr := s.call(t, map[string]any{"prompt": "  "}); !isErr || !strings.Contains(out, "prompt is required") {
		t.Errorf("prompt: %s", out)
	}
	if s.or.count() != 0 {
		t.Errorf("%d calls for bad input", s.or.count())
	}
	// The image is over the limit, but the answer isn't.
	s.r.ImageMaxBytes = int64(len(big)) - 1
	if out, isErr := s.call(t, map[string]any{"prompt": "x"}); !isErr || !strings.Contains(out, "over this runner's limit") {
		t.Errorf("oversized image: %s", out)
	}
	// The answer itself is far over the limit.
	s.r.ImageMaxBytes = 1000
	huge := newImageSetup(t, func(w http.ResponseWriter, n int) {
		imagesAnswer("", 0, big)(w, n)
		_, _ = w.Write(bytes.Repeat([]byte(" "), 5<<20))
	}, false)
	huge.r.ImageMaxBytes = 1000
	if out, isErr := huge.call(t, map[string]any{"prompt": "x"}); !isErr || !strings.Contains(out, "OpenRouter's answer is over this runner's limit") {
		t.Errorf("oversized answer: %s", out)
	}
	if len(files(t, s.outbox))+len(files(t, huge.outbox)) != 0 {
		t.Error("an oversized image was saved")
	}
	slow := newImageSetup(t, func(w http.ResponseWriter, n int) { time.Sleep(2 * time.Second) }, false)
	slow.r.ImageTimeout = 200 * time.Millisecond
	start := time.Now()
	if out, isErr := slow.call(t, map[string]any{"prompt": "x"}); !isErr || !strings.Contains(out, "did not answer within 200ms") {
		t.Errorf("timeout: %s", out)
	}
	if time.Since(start) > 1500*time.Millisecond {
		t.Errorf("the timeout took %s", time.Since(start))
	}
	// A link instead of bytes is never fetched.
	link := newImageSetup(t, func(w http.ResponseWriter, n int) {
		writeJSON(w, 200, map[string]any{"choices": []any{map[string]any{"message": map[string]any{"images": []any{map[string]any{"image_url": map[string]any{"url": "http://169.254.169.254/latest"}}}}}}})
	}, false)
	if out, isErr := link.call(t, map[string]any{"prompt": "x"}); !isErr || !strings.Contains(out, "as a link") {
		t.Errorf("link: %s", out)
	}
	// Bytes that aren't an image are refused.
	text := newImageSetup(t, func(w http.ResponseWriter, n int) {
		writeJSON(w, 200, map[string]any{"choices": []any{map[string]any{"message": map[string]any{"images": []any{map[string]any{"image_url": map[string]any{
			"url": "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("#!/bin/sh\nrm -rf /\n"))}}}}}}})
	}, false)
	if out, isErr := text.call(t, map[string]any{"prompt": "x"}); !isErr || !strings.Contains(out, "not a PNG, WebP or JPEG") {
		t.Errorf("not an image: %s", out)
	}
}

// The key comes from OPENROUTER_API_KEY first, then OpenCode's auth.json
// (its "openrouter" API entry), at --opencode-auth, $XDG_DATA_HOME or
// ~/.local/share. The fixtures are written here; no real file is read.
func TestOpenRouterKeyResolution(t *testing.T) {
	home := t.TempDir()
	authAt := func(dir, body string) string {
		p := filepath.Join(dir, "opencode", "auth.json")
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	fixture := `{"anthropic": {"type": "oauth", "refresh": "r", "access": "a", "expires": 1},
 "openrouter": {"type": "api", "key": "sk-or-v1-fromopencodeauthfile0000000000000000000000000000000000000000"}}`
	authAt(filepath.Join(home, ".local", "share"), fixture)

	r := &Runner{Environ: []string{"HOME=" + home, "OPENROUTER_API_KEY=sk-or-v1-fromenvironment"}}
	if k, src, err := r.openRouterKey(); err != nil || k != "sk-or-v1-fromenvironment" || src != "OPENROUTER_API_KEY" {
		t.Errorf("env: %q %q %v", k, src, err)
	}
	r.Environ = []string{"HOME=" + home}
	if k, src, err := r.openRouterKey(); err != nil || !strings.HasPrefix(k, "sk-or-v1-fromopencode") || !strings.Contains(src, "OpenCode's OpenRouter login") || strings.Contains(src, k) {
		t.Errorf("auth.json under HOME: %q %q %v", k, src, err)
	}
	// Home from the runner's setting wins over $HOME.
	r2 := &Runner{Home: home, Environ: []string{"HOME=/nonexistent"}}
	if k, _, err := r2.openRouterKey(); err != nil || !strings.HasPrefix(k, "sk-or-v1-fromopencode") {
		t.Errorf("Runner.Home: %q %v", k, err)
	}
	// $XDG_DATA_HOME.
	xdg := t.TempDir()
	authAt(xdg, `{"openrouter": {"type": "api", "key": "sk-or-v1-fromxdg"}}`)
	r.Environ = []string{"HOME=" + home, "XDG_DATA_HOME=" + xdg}
	if k, _, _ := r.openRouterKey(); k != "sk-or-v1-fromxdg" {
		t.Errorf("XDG_DATA_HOME: %q", k)
	}
	// --opencode-auth.
	other := authAt(t.TempDir(), `{"openrouter": {"key": "sk-or-v1-fromflag"}}`)
	r.OpenCodeAuth = other
	if k, _, _ := r.openRouterKey(); k != "sk-or-v1-fromflag" {
		t.Errorf("OpenCodeAuth: %q", k)
	}
	// OpenCode 2 keeps keys in its database; auth.json is what 1.x left.
	oc := filepath.Join(t.TempDir(), "opencode")
	if err := os.WriteFile(oc, []byte(`#!/bin/sh
case "$*" in --version) echo "opencode v2.6.7" ;; "models --standalone") ;;
"auth export --standalone") echo '[{"integrationID":"openrouter","active":true,"value":{"type":"key","key":"sk-or-v1-fromdb"}}]' ;; *) exit 1 ;; esac
`), 0o755); err != nil {
		t.Fatal(err)
	}
	r4 := &Runner{Home: home, Environ: []string{"HOME=" + home, "PATH=/usr/bin:/bin"},
		Detector: &detect.Detector{Only: []string{cli.OpenCode}, Home: home, Bins: map[string]string{cli.OpenCode: oc}}}
	if k, src, err := r4.openRouterKey(); err != nil || k != "sk-or-v1-fromdb" || !strings.Contains(src, "its database") {
		t.Errorf("OpenCode 2: %q %q %v", k, src, err)
	}
	// No key: an OAuth entry, no entry, broken JSON, a missing file, an
	// empty variable.
	for _, body := range []string{`{"openrouter": {"type": "oauth", "access": "x"}}`, `{"anthropic": {"type": "api", "key": "sk-ant-x"}}`, `{not json`, `{"openrouter": {"type": "api", "key": "  "}}`} {
		r := &Runner{OpenCodeAuth: authAt(t.TempDir(), body), Environ: []string{"OPENROUTER_API_KEY="}}
		if k, _, err := r.openRouterKey(); err == nil || k != "" {
			t.Errorf("%s: %q %v", body, k, err)
		}
	}
	r3 := &Runner{OpenCodeAuth: filepath.Join(t.TempDir(), "missing.json"), Environ: []string{}}
	if _, _, err := r3.openRouterKey(); err != errNoOpenRouterKey {
		t.Errorf("missing file: %v", err)
	}
}

func TestImageConfigAndName(t *testing.T) {
	for in, want := range map[string]string{"": "", "16:9": "aspect_ratio=16:9", "1024x1536": "aspect_ratio=2:3", "1080 x 1920": "aspect_ratio=9:16",
		"1024x1024": "aspect_ratio=1:1", "2k": "image_size=2K", "4K": "image_size=4K", "2550x3300": "aspect_ratio=3:4"} {
		cfg, err := imageConfig(in)
		got := ""
		for k, v := range cfg {
			got = k + "=" + v
		}
		if err != nil || got != want {
			t.Errorf("imageConfig(%q) = %q %v, want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"huge", "7:3", "0x0", "10x"} {
		if _, err := imageConfig(bad); err == nil {
			t.Errorf("imageConfig(%q) took it", bad)
		}
	}
	for in, want := range map[string]string{"": "image", "Flyer.PNG": "flyer", "../../etc/passwd": "etc-passwd", ".env": "image", "Hack Night 2026": "hack-night-2026",
		strings.Repeat("a", 80): strings.Repeat("a", 60), "日本": "image"} {
		if got := imageName(in); got != want {
			t.Errorf("imageName(%q) = %q, want %q", in, got, want)
		}
	}
}

// End to end: a run whose CLI calls generate_image on kolo's local MCP
// server (as Claude Code would) gets a PNG in its outbox, and the runner
// posts it with the reply. The key reaches only OpenRouter: not the CLI's
// environment, not Agora, not the log.
func TestGenerateImageEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	img := testPNG(t, 40, 30)
	or := newFakeOpenRouter(t, imagesAnswer("A flyer.", 0.039, img))
	s := newSetup(t, cli.Claude, `cfg=""; prev=""
for a in "$@"; do [ "$prev" = --mcp-config ] && cfg="$a"; prev="$a"; done
url=$(sed -n 's/.*"url":"\([^"]*\)".*/\1/p' "$cfg")
auth=$(sed -n 's/.*"Authorization":"\([^"]*\)".*/\1/p' "$cfg")
curl -s -X POST "$url" -H "Authorization: $auth" -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"generate_image","arguments":{"prompt":"A flyer for hack night","name":"flyer"}}}' > tool-result.json
echo '{"type":"result","is_error":false,"result":"Here is the flyer.","session_id":"sess-img"}'`)
	var logs strings.Builder
	var mu sync.Mutex
	s.r.Logf = func(format string, args ...any) {
		mu.Lock()
		logs.WriteString(fmt.Sprintf(format, args...) + "\n")
		mu.Unlock()
	}
	s.r.OpenRouterURL = or.URL + "/api/v1"
	s.r.OpenCodeAuth = filepath.Join(t.TempDir(), "none.json")
	s.r.Environ = append(s.r.Environ, "OPENROUTER_API_KEY="+fakeORKey)
	run := sampleRun()
	run.Agent.ImageModel = "openrouter/google/gemini-3.1-flash-image-preview"
	fin := s.runOne(t, run)
	if fin["status"] != "done" {
		t.Fatalf("finish %v\n%s", fin, logs.String())
	}
	if or.count() != 1 {
		t.Fatalf("OpenRouter calls %d\n%s", or.count(), logs.String())
	}
	posts := s.f.posts()
	if len(posts) != 1 || posts[0].Body["body"] != "Here is the flyer." {
		t.Fatalf("posts %v", posts)
	}
	if ids, _ := posts[0].Body["attachments"].([]any); len(ids) != 1 || ids[0] != "as-flyer.png" {
		t.Errorf("attachments %v", posts[0].Body["attachments"])
	}
	work := s.r.WorkDir(run)
	if b, err := os.ReadFile(filepath.Join(work, "outbox", "sent", "flyer.png")); err != nil || !bytes.Equal(b, img) {
		t.Errorf("the sent image: %v", err)
	}
	env, _ := os.ReadFile(s.argsF + ".env")
	if len(env) == 0 || bytes.Contains(env, []byte(fakeORKey)) || bytes.Contains(env, []byte("OPENROUTER_API_KEY")) {
		t.Errorf("the CLI's environment has the key (or was not written): %d bytes", len(env))
	}
	for _, rq := range s.f.requests() {
		b, _ := json.Marshal(rq)
		if bytes.Contains(b, []byte(fakeORKey)) {
			t.Errorf("the key was sent to Agora: %s", b)
		}
	}
	if strings.Contains(logs.String(), fakeORKey) || !strings.Contains(logs.String(), "generate_image with openrouter/google/gemini-3.1-flash-image-preview: 1 image(s)") {
		t.Errorf("log:\n%s", logs.String())
	}
	_ = filepath.Walk(work, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() {
			if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(fakeORKey)) {
				t.Errorf("the key is in %s", p)
			}
		}
		return nil
	})
	res, _ := os.ReadFile(filepath.Join(work, "tool-result.json"))
	if !bytes.Contains(res, []byte("flyer.png")) {
		t.Errorf("tool result: %s", res)
	}
}

// One run makes only so many images, over all its calls (0260).
func TestGenerateImagePerRun(t *testing.T) {
	s := newImageSetup(t, imagesAnswer("", 0.01, testPNG(t, 8, 8)), false)
	s.r.ImagesPerRun = 3
	if out, isErr := s.call(t, map[string]any{"prompt": "x", "count": 2}); isErr {
		t.Fatal(out)
	}
	// One is left: it is made, and the answer says why there is no second.
	if out, isErr := s.call(t, map[string]any{"prompt": "x", "count": 2}); isErr || !strings.Contains(out, "--images-per-run") {
		t.Errorf("the last one: %s", out)
	}
	if out, isErr := s.call(t, map[string]any{"prompt": "x"}); !isErr || !strings.Contains(out, "asked for 3 images") {
		t.Errorf("over the limit: %s", out)
	}
	if n := s.or.count(); n != 3 {
		t.Errorf("%d requests to OpenRouter, want 3", n)
	}
	s.r.ImagesPerRun = -1
	if out, isErr := s.call(t, map[string]any{"prompt": "x"}); isErr {
		t.Errorf("without a limit: %s", out)
	}
}
