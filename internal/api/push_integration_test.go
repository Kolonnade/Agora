package api_test

// Web Push subscriptions (issue 0028): browser session only, people only,
// known push services only, and each person sees and removes only theirs.

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

func browserSub(t *testing.T, endpoint string) map[string]any {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	return map[string]any{"endpoint": endpoint, "expirationTime": nil, "keys": map[string]string{
		"p256dh": base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()), "auth": base64.RawURLEncoding.EncodeToString(auth)}}
}

func TestPushSubscriptions(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{PushKey: "BPUBLIC"})
	alex, blake := e.Member("alex"), e.Member("blake")
	a, b := e.As(alex), e.As(blake)
	const ua = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

	// Subscribe from the browser: the device is named from its User-Agent.
	sub := browserSub(t, "https://fcm.googleapis.com/fcm/send/abc123")
	var got store.PushSubscription
	a.DoHeader("POST", "/api/v1/push/subscriptions", sub, http.Header{"User-Agent": {ua}}).Expect(t, http.StatusCreated).JSON(t, &got)
	if got.ID == 0 || got.Device != "Chrome on Mac" || got.Endpoint != sub["endpoint"] {
		t.Fatalf("subscribed: %+v", got)
	}
	var list struct {
		Subscriptions []store.PushSubscription `json:"subscriptions"`
		PublicKey     string                   `json:"public_key"`
		Enabled       bool                     `json:"enabled"`
	}
	a.Do("GET", "/api/v1/push/subscriptions", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Subscriptions) != 1 || !list.Enabled || list.PublicKey != "BPUBLIC" {
		t.Fatalf("list: %+v", list)
	}
	// The same browser again replaces the row; another person signing in on
	// it takes the subscription over.
	a.Do("POST", "/api/v1/push/subscriptions", sub).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/push/subscriptions", sub).Expect(t, http.StatusCreated)
	a.Do("GET", "/api/v1/push/subscriptions", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Subscriptions) != 0 {
		t.Fatalf("alex still has %d after blake took the browser over", len(list.Subscriptions))
	}

	// Bad input: unknown services (the server POSTs to the endpoint), plain
	// http, bad keys.
	for _, ep := range []string{"https://evil.example/push", "http://fcm.googleapis.com/x", "https://169.254.169.254/latest", "https://fcm.googleapis.com.evil.example/x"} {
		if code := a.Do("POST", "/api/v1/push/subscriptions", browserSub(t, ep)).Expect(t, http.StatusBadRequest).ErrCode(); code != "invalid" {
			t.Fatalf("%s: %s", ep, code)
		}
	}
	badKey := browserSub(t, "https://web.push.apple.com/QF1")
	badKey["keys"].(map[string]string)["p256dh"] = base64.RawURLEncoding.EncodeToString([]byte("not a point"))
	a.Do("POST", "/api/v1/push/subscriptions", badKey).Expect(t, http.StatusBadRequest)
	badAuth := browserSub(t, "https://web.push.apple.com/QF1")
	badAuth["keys"].(map[string]string)["auth"] = "c2hvcnQ"
	a.Do("POST", "/api/v1/push/subscriptions", badAuth).Expect(t, http.StatusBadRequest)

	// Remove by id: only your own.
	var mine store.PushSubscription
	a.Do("POST", "/api/v1/push/subscriptions", browserSub(t, "https://web.push.apple.com/QF2")).Expect(t, http.StatusCreated).JSON(t, &mine)
	b.Do("DELETE", "/api/v1/push/subscriptions/"+strconv.FormatInt(mine.ID, 10), nil).Expect(t, http.StatusNotFound)
	b.Do("DELETE", "/api/v1/push/subscriptions/nope", nil).Expect(t, http.StatusNotFound)
	a.Do("DELETE", "/api/v1/push/subscriptions/"+strconv.FormatInt(mine.ID, 10), nil).Expect(t, http.StatusNoContent)
	// Remove by endpoint: the browser turning itself off.
	b.Do("DELETE", "/api/v1/push/subscriptions?endpoint="+url.QueryEscape(sub["endpoint"].(string)), nil).Expect(t, http.StatusNoContent)
	b.Do("DELETE", "/api/v1/push/subscriptions?endpoint="+url.QueryEscape(sub["endpoint"].(string)), nil).Expect(t, http.StatusNotFound)

	// Keys can't subscribe, list or remove: only a browser shows
	// notifications.
	_, sec := e.AgentKey(alex, "cli")
	k := e.Bearer(sec)
	k.Do("GET", "/api/v1/push/subscriptions", nil).Expect(t, http.StatusForbidden)
	k.Do("POST", "/api/v1/push/subscriptions", browserSub(t, "https://fcm.googleapis.com/fcm/send/k")).Expect(t, http.StatusForbidden)
	k.Do("DELETE", "/api/v1/push/subscriptions/1", nil).Expect(t, http.StatusForbidden)
}

func TestPushSubscriptionsOff(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	a := e.As(e.Member("alex"))
	if code := a.Do("POST", "/api/v1/push/subscriptions", browserSub(t, "https://fcm.googleapis.com/fcm/send/x")).Expect(t, http.StatusServiceUnavailable).ErrCode(); code != "push_off" {
		t.Fatalf("code %s", code)
	}
	var list struct {
		Enabled bool `json:"enabled"`
	}
	a.Do("GET", "/api/v1/push/subscriptions", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if list.Enabled {
		t.Fatal("enabled without VAPID keys")
	}
}
