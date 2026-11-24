package push_test

// Web Push (issue 0028): the scheduling rules with an injectable clock, and
// the sender against a mock push service (410 cleanup, retries, clear
// pushes). The mock decrypts every push (RFC 8291) so the tests read the
// notification that would be shown.

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/Kolonnade/Agora/internal/push"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type clock struct{ ns atomic.Int64 }

func (c *clock) now() time.Time      { return time.Unix(0, c.ns.Load()) }
func (c *clock) add(d time.Duration) { c.ns.Add(int64(d)) }
func withClock(e *tu.Env) *clock {
	c := &clock{}
	// A whole second, so timestamps survive Postgres' microseconds.
	c.ns.Store(time.Now().Truncate(time.Second).UnixNano())
	e.Store.Clock = c.now
	// These tests are written around a 2 minute batch window; the default
	// is 30 s since 0113 (checked in internal/config), so pin it here.
	e.Store.PushDelay = 2 * time.Minute
	return c
}

// received is one push the mock service took.
type received struct {
	Host     string
	Path     string
	Header   http.Header
	Plain    []byte // decrypted payload
	Status   int
	Endpoint string
}

// mockService is a push service: every request, to any host, reaches it.
// reply picks each response; it defaults to 201.
type mockService struct {
	t     *testing.T
	srv   *httptest.Server
	mu    sync.Mutex
	got   []received
	keys  map[string]*ecdh.PrivateKey // endpoint -> the browser's key
	auths map[string][]byte
	reply func(n int, r *http.Request) (int, http.Header)
	// during runs once, inside a request, after the push was claimed.
	during func()
}

func newMock(t *testing.T) *mockService {
	m := &mockService{t: t, keys: map[string]*ecdh.PrivateKey{}, auths: map[string][]byte{}}
	m.srv = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockService) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	endpoint := "http://" + r.Host + r.URL.Path
	m.mu.Lock()
	n := len(m.got)
	key, auth := m.keys[endpoint], m.auths[endpoint]
	reply, during := m.reply, m.during
	m.during = nil // one shot
	m.mu.Unlock()
	status, h := http.StatusCreated, http.Header{}
	if reply != nil {
		status, h = reply(n, r)
	}
	var plain []byte
	if key != nil {
		var err error
		if plain, err = decrypt(key, auth, body); err != nil {
			m.t.Errorf("push to %s: decrypt: %v", endpoint, err)
		}
	}
	m.mu.Lock()
	m.got = append(m.got, received{Host: r.Host, Path: r.URL.Path, Header: r.Header.Clone(), Plain: plain, Status: status, Endpoint: endpoint})
	m.mu.Unlock()
	if during != nil {
		during()
	}
	for k, v := range h {
		w.Header()[k] = v
	}
	w.WriteHeader(status)
}

func (m *mockService) all() []received {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]received(nil), m.got...)
}

// client sends every request to the mock, whatever the endpoint's host,
// so endpoints can look like real push services.
func (m *mockService) client() *http.Client {
	addr := m.srv.Listener.Addr().String()
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}}
}

// subscribe makes a browser subscription for m on host.
func (m *mockService) subscribe(t *testing.T, e *tu.Env, who store.Member, host, ua string) store.PushSubscription {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	endpoint := "http://" + host + "/push/" + store.NewUUID()
	m.mu.Lock()
	m.keys[endpoint], m.auths[endpoint] = k, auth
	m.mu.Unlock()
	sub, err := e.Store.AddPushSubscription(context.Background(), who.ID, store.PushSubscription{
		Endpoint: endpoint, P256dh: base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()),
		Auth: base64.RawURLEncoding.EncodeToString(auth), UserAgent: ua})
	if err != nil {
		t.Fatal(err)
	}
	return sub
}

// decrypt opens an aes128gcm Web Push message (RFC 8188, RFC 8291).
func decrypt(ua *ecdh.PrivateKey, authSecret, body []byte) ([]byte, error) {
	if len(body) < 21 {
		return nil, io.ErrUnexpectedEOF
	}
	salt := body[:16]
	idLen := int(body[20])
	asPub := body[21 : 21+idLen]
	ct := body[21+idLen:]
	pub, err := ecdh.P256().NewPublicKey(asPub)
	if err != nil {
		return nil, err
	}
	secret, err := ua.ECDH(pub)
	if err != nil {
		return nil, err
	}
	mac := func(key []byte, parts ...[]byte) []byte {
		h := hmac.New(sha256.New, key)
		for _, p := range parts {
			h.Write(p)
		}
		return h.Sum(nil)
	}
	prkKey := mac(authSecret, secret)
	info := append(append(append([]byte("WebPush: info\x00"), ua.PublicKey().Bytes()...), asPub...), 1)
	ikm := mac(prkKey, info)
	prk := mac(salt, ikm)
	cek := mac(prk, []byte("Content-Encoding: aes128gcm\x00\x01"))[:16]
	nonce := mac(prk, []byte("Content-Encoding: nonce\x00\x01"))[:12]
	_ = binary.BigEndian.Uint32(body[16:20]) // record size
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return nil, err
	}
	i := len(plain) - 1
	for i >= 0 && plain[i] == 0 {
		i--
	}
	if i < 0 || plain[i] != 2 {
		return nil, io.ErrUnexpectedEOF
	}
	return plain[:i], nil
}

func service(t *testing.T, e *tu.Env, m *mockService) (*push.Service, *[]time.Duration) {
	t.Helper()
	priv, pub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	var slept []time.Duration
	return &push.Service{Store: e.Store, BaseURL: "https://agora.example", VAPIDPublicKey: pub, VAPIDPrivateKey: priv,
		Subject: "mailto:ops@example.com", HTTPClient: m.client(), Backoff: time.Second,
		Sleep: func(_ context.Context, d time.Duration) { slept = append(slept, d) }}, &slept
}

func schedule(t *testing.T, e *tu.Env, m store.Member) store.PushSchedule {
	t.Helper()
	s, err := e.Store.PushScheduleFor(context.Background(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func dueAt(t *testing.T, e *tu.Env, m store.Member, want time.Time) {
	t.Helper()
	s := schedule(t, e, m)
	if s.DueAt == nil || !s.DueAt.Equal(want) {
		t.Fatalf("push_due_at = %v, want %v", s.DueAt, want)
	}
}

func notDue(t *testing.T, e *tu.Env, m store.Member) {
	t.Helper()
	if s := schedule(t, e, m); s.DueAt != nil {
		t.Fatalf("push_due_at = %v, want none", *s.DueAt)
	}
}

func payloadOf(t *testing.T, r received) push.Payload {
	t.Helper()
	var p push.Payload
	if err := json.Unmarshal(r.Plain, &p); err != nil {
		t.Fatalf("payload %q: %v", r.Plain, err)
	}
	return p
}

func unpushed(t *testing.T, e *tu.Env, m store.Member) int {
	t.Helper()
	n := 0
	for _, it := range pending(t, e, m) {
		if it.PushedAt == nil {
			n++
		}
	}
	return n
}

func pending(t *testing.T, e *tu.Env, m store.Member) []store.NotificationItem {
	t.Helper()
	items, err := e.Store.PendingNotifications(context.Background(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func TestPushScheduling(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	clk := withClock(e)
	mock := newMock(t)
	svc, _ := service(t, e, mock)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	a := e.As(alex)

	// Without a subscription nothing is scheduled (the item is still kept,
	// for the evening email).
	a.Post(rm.Slug, "@blake before you subscribed")
	notDue(t, e, blake)
	e.As(blake).Do("POST", "/api/v1/notifications/clear", nil).Expect(t, http.StatusOK)
	mock.subscribe(t, e, blake, "fcm.googleapis.com", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Chrome/131.0 Safari/537.36")

	// 1. The first message goes out at +2m and includes everything in the
	// window.
	t0 := clk.now()
	m1 := a.Post(rm.Slug, "@blake the first thing")
	dueAt(t, e, blake, t0.Add(2*time.Minute))
	clk.add(time.Minute)
	a.Post(rm.Slug, "@blake and a second thing")
	dueAt(t, e, blake, t0.Add(2*time.Minute)) // already due: unchanged
	clk.add(59 * time.Second)
	if n := svc.RunOnce(ctx); n != 0 || len(mock.all()) != 0 {
		t.Fatalf("a push before it was due: %d sent", n)
	}
	clk.add(time.Second)
	if n := svc.RunOnce(ctx); n != 1 {
		t.Fatalf("at +2m: %d pushes, want 1", n)
	}
	got := mock.all()
	if len(got) != 1 {
		t.Fatalf("%d requests, want 1", len(got))
	}
	p := payloadOf(t, got[0])
	if p.WebPush != 8030 || p.Notification.Title != "2 new messages" || p.Notification.Body != "Alex in #"+rm.Slug ||
		p.Notification.Tag != "unread-"+blake.ID || p.Notification.Navigate != "https://agora.example/r/"+rm.Slug || p.AppBadge != 2 {
		t.Fatalf("batched payload: %+v", p)
	}
	if n := unpushed(t, e, blake); n != 0 {
		t.Fatalf("%d items left unpushed", n)
	}
	firstPush := clk.now()
	if s := schedule(t, e, blake); s.DueAt != nil || s.LastPushAt == nil || !s.LastPushAt.Equal(firstPush) {
		t.Fatalf("after the push: %+v", s)
	}

	// 2. Nothing new after a push means no further push, even much later.
	clk.add(3 * time.Hour)
	if n := svc.RunOnce(ctx); n != 0 || len(mock.all()) != 1 {
		t.Fatalf("pushed again with nothing new: %d", n)
	}

	// 3. A message during the cooldown goes out at last_push_at + 1h.
	t1 := clk.now()
	a.Post(rm.Slug, "@blake a fresh start")
	dueAt(t, e, blake, t1.Add(2*time.Minute)) // the old cooldown is long over
	clk.add(2 * time.Minute)
	svc.RunOnce(ctx)
	lastPush := clk.now()
	clk.add(10 * time.Minute)
	m4 := a.Post(rm.Slug, "@blake during the cooldown")
	dueAt(t, e, blake, lastPush.Add(time.Hour))
	clk.add(49 * time.Minute)
	if n := svc.RunOnce(ctx); n != 0 {
		t.Fatalf("pushed during the cooldown: %d", n)
	}
	clk.add(time.Minute)
	if n := svc.RunOnce(ctx); n != 1 {
		t.Fatalf("at the end of the cooldown: %d pushes, want 1", n)
	}
	got = mock.all()
	p = payloadOf(t, got[len(got)-1])
	if p.Notification.Title != "Alex in #"+rm.Slug || p.Notification.Body != "@blake during the cooldown" ||
		p.Notification.Navigate != "https://agora.example/r/"+rm.Slug+"?at="+m4.ID+"#m-"+m4.ID {
		t.Fatalf("single payload: %+v", p.Notification)
	}

	// 4. Returning resets the cooldown: the next message waits 2m, not 1h.
	e.As(blake).Do("POST", "/api/v1/notifications/clear", nil).Expect(t, http.StatusOK)
	if s := schedule(t, e, blake); s.LastPushAt != nil || s.DueAt != nil {
		t.Fatalf("Clear left %+v", s)
	}
	t2 := clk.now()
	clk.add(time.Second)
	a.Post(rm.Slug, "@blake right after you came back")
	dueAt(t, e, blake, t2.Add(time.Second+2*time.Minute))

	// 5. Returning during the 2m window means no push.
	clk.add(time.Minute)
	e.As(blake).Do("POST", "/api/v1/notifications/clear", nil).Expect(t, http.StatusOK)
	notDue(t, e, blake)
	before := len(mock.all())
	clk.add(5 * time.Minute)
	if n := svc.RunOnce(ctx); n != 0 || len(mock.all()) != before {
		t.Fatalf("pushed after the person came back: %d", n)
	}

	// 6. A person Active when the push fires gets none, and the items wait
	// for Clear.
	a.Post(rm.Slug, "@blake while you were away")
	clk.add(2 * time.Minute)
	if err := e.Store.SetPresence(ctx, store.NewUUID(), blake.ID, true); err != nil {
		t.Fatal(err)
	}
	if n := svc.RunOnce(ctx); n != 0 || len(mock.all()) != before {
		t.Fatalf("pushed to an Active person: %d", n)
	}
	notDue(t, e, blake)
	if n := unpushed(t, e, blake); n != 1 {
		t.Fatalf("%d unpushed items, want 1", n)
	}
	_ = m1
}

// A message that arrives while a push is being sent lands in the next one.
func TestPushMessageDuringSendLandsInNextBatch(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	clk := withClock(e)
	mock := newMock(t)
	svc, _ := service(t, e, mock)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	a := e.As(alex)
	mock.subscribe(t, e, blake, "fcm.googleapis.com", "")

	a.Post(rm.Slug, "@blake one")
	clk.add(2 * time.Minute)
	pushedAt := clk.now()
	var late store.Message
	mock.during = func() {
		late = a.Post(rm.Slug, "@blake sent while the push was in flight")
	}
	if n := svc.RunOnce(ctx); n != 1 {
		t.Fatalf("%d pushes, want 1", n)
	}
	if p := payloadOf(t, mock.all()[0]); p.Notification.Body != "@blake one" {
		t.Fatalf("first push: %+v", p.Notification)
	}
	items := pending(t, e, blake)
	if len(items) != 2 || items[1].MessageID != late.ID || items[1].PushedAt != nil {
		t.Fatalf("items: %+v", items)
	}
	dueAt(t, e, blake, pushedAt.Add(time.Hour))
	clk.add(time.Hour)
	if n := svc.RunOnce(ctx); n != 1 {
		t.Fatalf("next batch: %d pushes, want 1", n)
	}
	got := mock.all()
	if p := payloadOf(t, got[len(got)-1]); p.Notification.Body != "@blake sent while the push was in flight" {
		t.Fatalf("next push: %+v", p.Notification)
	}
}

// Push off in settings: nothing is scheduled; hidden previews keep the
// text out of the notification.
func TestPushSettings(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	clk := withClock(e)
	mock := newMock(t)
	svc, _ := service(t, e, mock)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	a, b := e.As(alex), e.As(blake)
	mock.subscribe(t, e, blake, "fcm.googleapis.com", "")

	b.Do("PATCH", "/api/v1/me/notifications", map[string]any{"push_enabled": false}).Expect(t, http.StatusOK)
	a.Post(rm.Slug, "@blake are you there?")
	notDue(t, e, blake)

	b.Do("PATCH", "/api/v1/me/notifications", map[string]any{"push_enabled": true, "hide_previews": true}).Expect(t, http.StatusOK)
	b.Do("POST", "/api/v1/notifications/clear", nil).Expect(t, http.StatusOK)
	a.Post(rm.Slug, "@blake the secret plan")
	clk.add(2 * time.Minute)
	if n := svc.RunOnce(ctx); n != 1 {
		t.Fatalf("%d pushes", n)
	}
	p := payloadOf(t, mock.all()[0])
	if p.Notification.Title != "Alex in #"+rm.Slug || strings.Contains(string(mock.all()[0].Plain), "secret") {
		t.Fatalf("hidden previews leaked the text: %s", mock.all()[0].Plain)
	}
}

func TestPushSender(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	withClock(e)
	mock := newMock(t)
	svc, slept := service(t, e, mock)
	blake := e.Member("blake")
	body := []byte(`{"web_push":8030,"notification":{"title":"t","navigate":"https://agora.example/","tag":"x"}}`)
	subs := func() []store.PushSubscription {
		s, err := e.Store.PushSubscriptions(ctx, blake.ID)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	// Success: the headers a push service needs, and last_success_at.
	ok := mock.subscribe(t, e, blake, "fcm.googleapis.com", "")
	if r := svc.Send(ctx, ok, body); r != push.Delivered {
		t.Fatalf("send: %v", r)
	}
	req := mock.all()[0]
	if string(req.Plain) != string(body) {
		t.Fatalf("decrypted %q", req.Plain)
	}
	h := req.Header
	if h.Get("Content-Encoding") != "aes128gcm" || h.Get("TTL") == "" || h.Get("Topic") != push.Topic || !strings.HasPrefix(h.Get("Authorization"), "vapid t=") {
		t.Fatalf("headers: %v", h)
	}
	jwt := strings.TrimPrefix(strings.Split(h.Get("Authorization"), ",")[0], "vapid t=")
	claims, _ := base64.RawURLEncoding.DecodeString(strings.Split(jwt, ".")[1])
	if !strings.Contains(string(claims), `"sub":"mailto:ops@example.com"`) {
		t.Fatalf("VAPID claims: %s", claims)
	}
	if s := subs(); len(s) != 1 || s[0].LastSuccessAt == nil {
		t.Fatalf("last_success_at not recorded: %+v", s)
	}

	// 5xx and 429 are retried with backoff; Retry-After is honored.
	start := len(mock.all())
	mock.reply = func(n int, r *http.Request) (int, http.Header) {
		switch n - start {
		case 0:
			return http.StatusServiceUnavailable, nil
		case 1:
			return http.StatusTooManyRequests, http.Header{"Retry-After": {"7"}}
		case 2:
			return http.StatusInternalServerError, nil
		}
		return http.StatusCreated, nil
	}
	if r := svc.Send(ctx, ok, body); r != push.Delivered {
		t.Fatalf("send after retries: %v", r)
	}
	if n := len(mock.all()) - start; n != 4 {
		t.Fatalf("%d attempts, want 4", n)
	}
	if want := []time.Duration{time.Second, 7 * time.Second, 4 * time.Second}; len(*slept) != 3 || (*slept)[0] != want[0] || (*slept)[1] != want[1] || (*slept)[2] != want[2] {
		t.Fatalf("backoff %v, want %v", *slept, want)
	}

	// A service that keeps failing: given up after push.Attempts, kept.
	start = len(mock.all())
	mock.reply = func(int, *http.Request) (int, http.Header) { return http.StatusBadGateway, nil }
	if r := svc.Send(ctx, ok, body); r != push.Failed {
		t.Fatalf("send to a failing service: %v", r)
	}
	if n := len(mock.all()) - start; n != push.Attempts {
		t.Fatalf("%d attempts, want %d", n, push.Attempts)
	}
	if len(subs()) != 1 {
		t.Fatal("a failing service's subscription was deleted")
	}

	// 410 and 404 delete the subscription, without retrying.
	for _, status := range []int{http.StatusGone, http.StatusNotFound} {
		dead := mock.subscribe(t, e, blake, "updates.push.services.mozilla.com", "")
		start = len(mock.all())
		mock.reply = func(int, *http.Request) (int, http.Header) { return status, nil }
		if r := svc.Send(ctx, dead, body); r != push.Gone {
			t.Fatalf("%d: %v", status, r)
		}
		if n := len(mock.all()) - start; n != 1 {
			t.Fatalf("%d: %d attempts, want 1", status, n)
		}
		for _, s := range subs() {
			if s.Endpoint == dead.Endpoint {
				t.Fatalf("%d: subscription kept", status)
			}
		}
	}
	if len(subs()) != 1 {
		t.Fatalf("the live subscription went too: %+v", subs())
	}
}

// RunOnce sends one push to every device, and a 410 from one removes only
// that device.
func TestPushEveryDeviceAndCleanup(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	clk := withClock(e)
	mock := newMock(t)
	svc, _ := service(t, e, mock)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	live := mock.subscribe(t, e, blake, "fcm.googleapis.com", "")
	dead := mock.subscribe(t, e, blake, "updates.push.services.mozilla.com", "")
	mock.reply = func(_ int, r *http.Request) (int, http.Header) {
		if strings.Contains(r.Host, "mozilla") {
			return http.StatusGone, nil
		}
		return http.StatusCreated, nil
	}
	e.As(alex).Post(rm.Slug, "@blake hello")
	clk.add(2 * time.Minute)
	svc.RunOnce(ctx)
	got := mock.all()
	if len(got) != 2 {
		t.Fatalf("%d requests, want one per device", len(got))
	}
	subs, _ := e.Store.PushSubscriptions(ctx, blake.ID)
	if len(subs) != 1 || subs[0].Endpoint != live.Endpoint || subs[0].Endpoint == dead.Endpoint {
		t.Fatalf("after a 410: %+v", subs)
	}
}

// Clear after a push closes it with a silent "clear" push, except on
// Safari, which must show something for every push. A Clear with nothing
// pushed sends nothing.
func TestPushClear(t *testing.T) {
	var svc *push.Service
	e := tu.NewEnv(t, tu.Options{PushKey: "test", OnCleared: func(id string) { svc.Cleared(context.Background(), id) }})
	ctx := context.Background()
	clk := withClock(e)
	mock := newMock(t)
	svc, _ = service(t, e, mock)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	chrome := mock.subscribe(t, e, blake, "fcm.googleapis.com", "")
	mock.subscribe(t, e, blake, "web.push.apple.com", "")

	e.As(alex).Post(rm.Slug, "@blake hello")
	e.As(blake).Do("POST", "/api/v1/notifications/clear", nil).Expect(t, http.StatusOK)
	if n := len(mock.all()); n != 0 {
		t.Fatalf("Clear before any push sent %d pushes", n)
	}

	e.As(alex).Post(rm.Slug, "@blake hello again")
	clk.add(2 * time.Minute)
	svc.RunOnce(ctx)
	if n := len(mock.all()); n != 2 {
		t.Fatalf("%d pushes, want 2 (both devices)", n)
	}
	e.As(blake).Do("POST", "/api/v1/notifications/clear", nil).Expect(t, http.StatusOK)
	got := mock.all()[2:]
	if len(got) != 1 || got[0].Endpoint != chrome.Endpoint {
		t.Fatalf("clear pushes: %+v", got)
	}
	var c map[string]string
	if err := json.Unmarshal(got[0].Plain, &c); err != nil || c["type"] != "clear" || c["tag"] != "unread-"+blake.ID {
		t.Fatalf("clear payload %s", got[0].Plain)
	}
}

func TestBuildPayload(t *testing.T) {
	msg := func(sender, room, body string) store.PushMessage {
		return store.PushMessage{ID: "m-" + sender, RoomSlug: room, Sender: sender, Body: body}
	}
	long := strings.Repeat("word ", 60)
	p := push.BuildPayload(store.PushBatch{MemberID: "u1", Messages: []store.PushMessage{msg("Alex", "general", long)}}, "https://a.example/")
	if p.Notification.Title != "Alex in #general" || len([]rune(p.Notification.Body)) > push.PreviewRunes+1 || !strings.HasSuffix(p.Notification.Body, "…") {
		t.Fatalf("single: %+v", p.Notification)
	}
	if p.Notification.Navigate != "https://a.example/r/general?at=m-Alex#m-m-Alex" || p.Notification.Data.URL != p.Notification.Navigate {
		t.Fatalf("link: %q", p.Notification.Navigate)
	}
	thread := store.PushMessage{ID: "r1", ThreadID: "t1", RoomSlug: "general", Sender: "Sam", Body: "in a thread"}
	if got := push.MessagePath(thread); got != "/r/general/t/t1?at=r1#tm-r1" {
		t.Fatalf("thread link %q", got)
	}
	p = push.BuildPayload(store.PushBatch{MemberID: "u1", Messages: []store.PushMessage{
		msg("Alex", "general", "a"), msg("Sam", "hardware", "b"), msg("Kim", "general", "c"), msg("Lee", "general", "d"), msg("Alex", "general", "e"),
	}}, "https://a.example")
	if p.Notification.Title != "5 new messages" || p.Notification.Body != "Alex, Sam and 2 others in #general, #hardware" || p.Notification.Navigate != "https://a.example/" {
		t.Fatalf("several: %+v", p.Notification)
	}
	p = push.BuildPayload(store.PushBatch{MemberID: "u1", Messages: []store.PushMessage{msg("Alex", "general", "a"), msg("Sam", "general", "b")}}, "https://a.example")
	if p.Notification.Body != "Alex and Sam in #general" || p.Notification.Navigate != "https://a.example/r/general" {
		t.Fatalf("one room: %+v", p.Notification)
	}
	p = push.BuildPayload(store.PushBatch{MemberID: "u1", HidePreviews: true, Messages: []store.PushMessage{msg("Alex", "general", "the secret")}}, "https://a.example")
	if p.Notification.Body != "New message" {
		t.Fatalf("hidden preview: %+v", p.Notification)
	}
	if got := push.Preview("**bold**\n\n> quoted `code`\tand\u0007 more", 120); got != "bold > quoted code and more" {
		t.Fatalf("preview %q", got)
	}
}

func TestCheckEndpoint(t *testing.T) {
	for _, ok := range []string{"https://fcm.googleapis.com/fcm/send/abc", "https://jmt17.google.com/fcm/send/abc", "https://web.push.apple.com/QF", "https://updates.push.services.mozilla.com/wpush/v2/x", "https://wns2-bl2p.notify.windows.com/w/?token=x"} {
		if err := push.CheckEndpoint(ok, push.DefaultHosts); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"http://fcm.googleapis.com/x", "https://evil.example/x", "https://fcm.googleapis.com.evil.example/x", "https://127.0.0.1/x", "https://notgoogle.com/x",
		"https://fcm.googleapis.com:8443/x", "https://user@fcm.googleapis.com/x", "not a url", "https://evilgoogleapis.com/x"} {
		if err := push.CheckEndpoint(bad, push.DefaultHosts); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	if got := store.DeviceName("Mozilla/5.0 (iPhone; CPU iPhone OS 18_4 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.4 Mobile/15E148 Safari/604.1"); got != "Safari on iPhone" {
		t.Errorf("iPhone: %q", got)
	}
	if got := store.DeviceName("Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:133.0) Gecko/20100101 Firefox/133.0"); got != "Firefox on Windows" {
		t.Errorf("Firefox: %q", got)
	}
	if got := store.DeviceName("Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 Chrome/131.0 Mobile Safari/537.36"); got != "Chrome on Android" {
		t.Errorf("Android: %q", got)
	}
}

// Two pollers (two server processes) running at once push each person
// once: FOR UPDATE SKIP LOCKED.
func TestPushTwoPollers(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	clk := withClock(e)
	mock := newMock(t)
	svc1, _ := service(t, e, mock)
	svc2 := *svc1
	alex := e.Member("alex")
	var people []store.Member
	for _, h := range []string{"blake", "casey", "dana", "eli", "fern", "gus"} {
		people = append(people, e.Member(h))
	}
	rm := e.Room(alex, "Studio", people...)
	for _, p := range people {
		mock.subscribe(t, e, p, "fcm.googleapis.com", "")
		e.As(alex).Post(rm.Slug, "@"+p.Handle+" ping")
	}
	clk.add(2 * time.Minute)
	var wg sync.WaitGroup
	var sent atomic.Int32
	for _, s := range []*push.Service{svc1, &svc2} {
		wg.Add(1)
		go func(s *push.Service) {
			defer wg.Done()
			sent.Add(int32(s.RunOnce(ctx)))
		}(s)
	}
	wg.Wait()
	if n := sent.Load(); n != int32(len(people)) {
		t.Fatalf("%d pushes, want %d", n, len(people))
	}
	seen := map[string]int{}
	for _, r := range mock.all() {
		seen[r.Endpoint]++
	}
	if len(seen) != len(people) {
		t.Fatalf("%d devices pushed, want %d", len(seen), len(people))
	}
	for ep, n := range seen {
		if n != 1 {
			t.Fatalf("%s pushed %d times", ep, n)
		}
	}
}
