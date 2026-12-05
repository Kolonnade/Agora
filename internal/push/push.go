// Package push sends Web Push notifications (issue 0028,
// docs/notifications.md#web-push): the poller that claims due pushes, the
// payload, and the sender with its retries and dead-subscription cleanup.
package push

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/Kolonnade/Agora/internal/store"
)

// Defaults.
const (
	DefaultPollEvery = 20 * time.Second
	// PreviewRunes is about how long a message preview is.
	PreviewRunes = 120
	// Attempts is how many times one push is tried on 429 and 5xx.
	Attempts = 4
	// TTL is how long a push service keeps an undelivered push.
	TTL = 24 * 60 * 60
	// Topic lets a push service replace an undelivered push with a newer
	// one for the same device.
	Topic = "agora-unread"
)

// Service is the push worker.
type Service struct {
	Store   *store.Store
	Log     *slog.Logger
	BaseURL string // public origin, for the notification's link

	VAPIDPublicKey  string
	VAPIDPrivateKey string
	Subject         string // mailto: or https: contact for push services

	// HTTPClient sends the requests; nil is a client with a 15 s timeout.
	HTTPClient webpush.HTTPClient
	// Sleep waits between retries; nil is a context-aware time.Sleep.
	// Tests replace it.
	Sleep func(ctx context.Context, d time.Duration)
	// Backoff is the first retry delay (doubled each attempt); 0 is 1 s.
	Backoff time.Duration
	// Kick, when set, makes Run poll at once (store.Store.PushKick).
	Kick chan struct{}
}

// Run polls for due pushes every `every` until ctx ends.
func (s *Service) Run(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = DefaultPollEvery
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		s.RunOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.Kick: // an attention push is due now (0146); nil never fires
		}
	}
}

// RunOnce claims every due push and sends it. It returns how many people
// were sent a push.
func (s *Service) RunOnce(ctx context.Context) int {
	sent := 0
	for {
		batches, err := s.Store.ClaimDuePushes(ctx, 50)
		if err != nil {
			s.log().Error("push: claim due", "err", err)
			return sent
		}
		for _, b := range batches {
			p := BuildPayload(b, s.BaseURL)
			body, err := json.Marshal(p)
			if err != nil {
				continue
			}
			for _, sub := range b.Subscriptions {
				s.Send(ctx, sub, body)
			}
			sent++
		}
		if len(batches) < 50 {
			return sent
		}
	}
}

// Cleared closes the person's shown notification on every device that
// takes silent pushes: a "clear" push. Safari subscriptions are skipped,
// because Safari needs every push to show a notification; there the next
// push replaces the old one by its tag, and the page closes it on return.
func (s *Service) Cleared(ctx context.Context, memberID string) {
	subs, err := s.Store.PushSubscriptions(ctx, memberID)
	if err != nil {
		s.log().Error("push: subscriptions", "member", memberID, "err", err)
		return
	}
	body, _ := json.Marshal(map[string]string{"type": "clear", "tag": Tag(memberID)})
	for _, sub := range subs {
		if sub.Apple() {
			continue
		}
		s.Send(ctx, sub, body)
	}
}

// Result is what happened to one push.
type Result int

const (
	Delivered Result = iota // the push service took it
	Gone                    // 404/410: the subscription was deleted
	Failed                  // anything else, after retries
)

// Send sends one encrypted push to one subscription. 404 and 410 delete the
// subscription; 429 and 5xx are retried with backoff (honoring
// Retry-After); success records last_success_at.
func (s *Service) Send(ctx context.Context, sub store.PushSubscription, body []byte) Result {
	backoff := s.Backoff
	if backoff <= 0 {
		backoff = time.Second
	}
	host := hostOf(sub.Endpoint)
	for attempt := 1; ; attempt++ {
		resp, err := webpush.SendNotificationWithContext(ctx, body, &webpush.Subscription{
			Endpoint: sub.Endpoint, Keys: webpush.Keys{P256dh: sub.P256dh, Auth: sub.Auth},
		}, &webpush.Options{
			HTTPClient:      s.client(),
			Subscriber:      strings.TrimPrefix(s.Subject, "mailto:"), // the library adds mailto: itself
			VAPIDPublicKey:  s.VAPIDPublicKey,
			VAPIDPrivateKey: s.VAPIDPrivateKey,
			TTL:             TTL,
			Topic:           Topic,
			Urgency:         webpush.UrgencyNormal,
		})
		status := 0
		var retryAfter time.Duration
		if resp != nil {
			status = resp.StatusCode
			retryAfter = parseRetryAfter(resp.Header.Get("Retry-After"))
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
		}
		switch {
		case err == nil && status >= 200 && status < 300:
			if err := s.Store.PushDelivered(ctx, sub.Endpoint); err != nil {
				s.log().Error("push: record delivery", "err", err)
			}
			return Delivered
		case err == nil && (status == http.StatusNotFound || status == http.StatusGone):
			if err := s.Store.DropPushEndpoint(ctx, sub.Endpoint); err != nil {
				s.log().Error("push: drop subscription", "err", err)
			}
			s.log().Info("push: subscription gone, removed", "member", sub.MemberID, "service", host, "status", status)
			return Gone
		case (err != nil || status == http.StatusTooManyRequests || status >= 500) && attempt < Attempts && ctx.Err() == nil:
			wait := backoff << (attempt - 1)
			if retryAfter > wait && retryAfter <= time.Minute {
				wait = retryAfter
			}
			s.sleep(ctx, wait)
		default:
			s.log().Warn("push: not delivered", "member", sub.MemberID, "service", host, "status", status, "err", err, "attempts", attempt)
			return Failed
		}
	}
}

func (s *Service) client() webpush.HTTPClient {
	if s.HTTPClient != nil {
		return s.HTTPClient
	}
	return &http.Client{Timeout: 15 * time.Second}
}

func (s *Service) sleep(ctx context.Context, d time.Duration) {
	if s.Sleep != nil {
		s.Sleep(ctx, d)
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func parseRetryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return time.Until(t)
	}
	return 0
}

func hostOf(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return p.Host
}

// Tag is the notification tag for a person: each push replaces the last.
func Tag(memberID string) string { return "unread-" + memberID }

// Payload is a Declarative Web Push message (Safari 18.4+ shows it without
// running the service worker). Other browsers hand the same JSON to
// /sw.js, which shows payload.notification itself.
type Payload struct {
	WebPush      int          `json:"web_push"` // 8030 marks it declarative
	Notification Notification `json:"notification"`
	AppBadge     int          `json:"app_badge,omitempty"`
}

// Notification is the notification to show.
type Notification struct {
	Title    string           `json:"title"`
	Body     string           `json:"body,omitempty"`
	Navigate string           `json:"navigate"` // absolute URL; data.url for the service worker
	Tag      string           `json:"tag"`
	Lang     string           `json:"lang,omitempty"`
	Data     NotificationData `json:"data"`
}

// NotificationData travels with the notification to notificationclick.
type NotificationData struct {
	URL string `json:"url"`
}

// BuildPayload writes one notification for a batch: who and where, and a
// preview unless the person hides them.
func BuildPayload(b store.PushBatch, baseURL string) Payload {
	msgs := b.Messages
	var title, body, path string
	if len(msgs) == 1 {
		m := msgs[0]
		title = m.Sender + " in #" + m.RoomSlug
		if b.HidePreviews {
			body = "New message"
		} else {
			body = Preview(m.Body, PreviewRunes)
		}
		path = MessagePath(m)
	} else {
		title = strconv.Itoa(len(msgs)) + " new messages"
		var senders, rooms []string
		seenS, seenR := map[string]bool{}, map[string]bool{}
		for _, m := range msgs {
			if !seenS[m.Sender] {
				seenS[m.Sender] = true
				senders = append(senders, m.Sender)
			}
			if !seenR[m.RoomSlug] {
				seenR[m.RoomSlug] = true
				rooms = append(rooms, "#"+m.RoomSlug)
			}
		}
		body = listNames(senders, "others") + " in " + listRooms(rooms)
		if len(rooms) == 1 {
			path = "/r/" + url.PathEscape(msgs[0].RoomSlug)
		} else {
			path = "/" // home: the sidebar shows which rooms are unread
		}
	}
	link := strings.TrimSuffix(baseURL, "/") + path
	return Payload{
		WebPush: 8030,
		Notification: Notification{
			Title: title, Body: body, Navigate: link, Tag: Tag(b.MemberID), Lang: "en",
			Data: NotificationData{URL: link},
		},
		AppBadge: len(msgs),
	}
}

// MessagePath links to a message in its room, or in its thread.
func MessagePath(m store.PushMessage) string {
	base := "/r/" + url.PathEscape(m.RoomSlug)
	if m.ThreadID != "" {
		return base + "/t/" + url.PathEscape(m.ThreadID) + "?at=" + m.ID + "#tm-" + m.ID
	}
	return base + "?at=" + m.ID + "#m-" + m.ID
}

// listNames: "Alex", "Alex and Sam", "Alex, Sam and Kim",
// "Alex, Sam and 2 others".
func listNames(names []string, others string) string {
	switch n := len(names); {
	case n == 1:
		return names[0]
	case n <= 3:
		return strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	default:
		return names[0] + ", " + names[1] + " and " + strconv.Itoa(n-2) + " " + others
	}
}

// listRooms: "#a", "#a, #b", "#a, #b, #c", "#a, #b and 2 more".
func listRooms(rooms []string) string {
	if len(rooms) <= 3 {
		return strings.Join(rooms, ", ")
	}
	return rooms[0] + ", " + rooms[1] + " and " + strconv.Itoa(len(rooms)-2) + " more"
}

// Preview flattens a message to one line of about n characters: Markdown
// markers and runs of white space are dropped, control characters removed.
func Preview(s string, n int) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space = b.Len() > 0
			continue
		case unicode.IsControl(r), r == '*', r == '`', r == '#' && !space && b.Len() == 0, r == '>' && b.Len() == 0:
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if utf8.RuneCountInString(out) <= n {
		return out
	}
	runes := []rune(out)
	cut := string(runes[:n])
	if i := strings.LastIndexByte(cut, ' '); i > n/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,.;:") + "…"
}

// ErrBadSubscription: the endpoint or keys of a subscription are unusable.
var ErrBadSubscription = errors.New("push: bad subscription")

// DefaultHosts are the push services a subscription may point at: Google
// (Chrome and Chromium browsers: fcm.googleapis.com, and hosts such as
// jmt17.google.com), Mozilla, Apple and Microsoft (Edge). Pushes are POSTs
// from the server, so an arbitrary URL is not accepted.
var DefaultHosts = []string{"googleapis.com", "google.com", "push.services.mozilla.com", "push.apple.com", "notify.windows.com"}

// CheckEndpoint accepts an https URL on one of hosts (a host or a suffix of
// it), on the default port.
func CheckEndpoint(endpoint string, hosts []string) error {
	if len(endpoint) > 2048 {
		return fmt.Errorf("%w: endpoint too long", ErrBadSubscription)
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Hostname() == "" {
		return fmt.Errorf("%w: endpoint must be an https URL of a push service", ErrBadSubscription)
	}
	h := strings.ToLower(u.Hostname())
	for _, ok := range hosts {
		ok = strings.ToLower(ok)
		if h == ok || strings.HasSuffix(h, "."+ok) {
			return nil
		}
	}
	return fmt.Errorf("%w: %s is not a known push service", ErrBadSubscription, h)
}
