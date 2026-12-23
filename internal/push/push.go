// Package push sends Agora's Web Push notifications (issue 0028,
// docs/notifications.md#web-push): the poller that claims due pushes, what
// a notification says and links to, and the cleanup of dead subscriptions.
// Kampanile's push package encrypts and sends them, with its retries.
package push

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
	kampanile "github.com/Kolonnade/Kampanile/push"
	"github.com/Kolonnade/Kampanile/vapid"
)

// Defaults.
const (
	DefaultPollEvery = 20 * time.Second
	// PreviewRunes is about how long a message preview is.
	PreviewRunes = 120
	// TTL is how long a push service keeps an undelivered push, in seconds.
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

	Keys vapid.Keys

	// HTTPClient sends the requests; nil is Kampanile's client.
	HTTPClient kampanile.HTTPClient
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
		// Several people at a time, each with a limit: one person's device
		// that never answers must not hold up everybody's notifications.
		var wg sync.WaitGroup
		slots := make(chan struct{}, kampanile.Workers)
		for _, b := range batches {
			p := BuildPayload(b, s.BaseURL)
			body, err := json.Marshal(p)
			if err != nil {
				continue
			}
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				s.sendAll(ctx, b.Subscriptions, body)
			})
			sent++
		}
		wg.Wait()
		if len(batches) < 50 {
			return sent
		}
	}
}

// sendAll sends body to one person's devices, within PersonTimeout.
func (s *Service) sendAll(ctx context.Context, subs []store.PushSubscription, body []byte) {
	ctx, cancel := context.WithTimeout(ctx, kampanile.PersonTimeout)
	defer cancel()
	for _, sub := range subs {
		if ctx.Err() != nil {
			s.log().Warn("push: out of time for this person's other devices", "member", sub.MemberID)
			return
		}
		s.Send(ctx, sub, body)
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
	body := kampanile.ClearPayload(Tag(memberID))
	subs = slices.DeleteFunc(subs, func(sub store.PushSubscription) bool { return subscription(sub).Apple() })
	s.sendAll(ctx, subs, body)
}

// Send sends one encrypted push to one subscription. Success records
// last_success_at; Gone (404 or 410) deletes the subscription.
func (s *Service) Send(ctx context.Context, sub store.PushSubscription, body []byte) kampanile.Result {
	sender := kampanile.Sender{Keys: s.Keys, Topic: Topic, TTL: TTL, HTTPClient: s.HTTPClient,
		Sleep: s.Sleep, Backoff: s.Backoff, Log: s.log().With("member", sub.MemberID)}
	r := sender.Send(ctx, subscription(sub), body)
	switch r {
	case kampanile.Delivered:
		if err := s.Store.PushDelivered(ctx, sub.Endpoint); err != nil {
			s.log().Error("push: record delivery", "err", err)
		}
	case kampanile.Gone:
		if err := s.Store.DropPushEndpoint(ctx, sub.Endpoint); err != nil {
			s.log().Error("push: drop subscription", "err", err)
		}
	}
	return r
}

func subscription(s store.PushSubscription) kampanile.Subscription {
	return kampanile.Subscription{Endpoint: s.Endpoint, P256dh: s.P256dh, Auth: s.Auth}
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Tag is the notification tag for a person: each push replaces the last.
func Tag(memberID string) string { return kampanile.Tag("unread", memberID) }

// BuildPayload writes one notification for a batch: who and where, and a
// preview unless the person hides them.
func BuildPayload(b store.PushBatch, baseURL string) kampanile.Payload {
	msgs := b.Messages
	var title, body, path string
	if len(msgs) == 1 {
		m := msgs[0]
		title = m.Sender + " in #" + m.RoomSlug
		if b.HidePreviews {
			body = "New message"
		} else {
			body = kampanile.Preview(m.Body, PreviewRunes)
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
	return kampanile.BuildPayload(kampanile.Message{
		Title: title, Body: body, URL: link, Tag: Tag(b.MemberID), Lang: "en", Badge: len(msgs),
	})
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
