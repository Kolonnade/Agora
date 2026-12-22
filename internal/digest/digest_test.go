package digest_test

// The evening email (issue 0029) with an injectable clock and a fake
// mailer: once per local day, cancelled by Clear or by being Active, time
// zones and DST, hidden previews, agents and bad addresses, the unsubscribe
// token, failed sends and two processes.

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/digest"
	"github.com/Kolonnade/Agora/internal/mail"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

func TestMain(m *testing.M) { tu.Main(m) }

type clock struct{ ns atomic.Int64 }

func (c *clock) now() time.Time      { return time.Unix(0, c.ns.Load()) }
func (c *clock) set(t time.Time)     { c.ns.Store(t.UnixNano()) }
func (c *clock) add(d time.Duration) { c.ns.Add(int64(d)) }

func setup(t *testing.T, start time.Time) (*tu.Env, *clock, *mail.Fake, *digest.Service) {
	t.Helper()
	e := tu.NewEnv(t, tu.Options{})
	c := &clock{}
	c.set(start)
	e.Store.Clock = c.now
	f := &mail.Fake{}
	return e, c, f, &digest.Service{Store: e.Store, Mailer: f, BaseURL: "https://agora.example", Key: digest.UnsubscribeKey([]byte("test cookie key"))}
}

func settings(t *testing.T, e *tu.Env, m store.Member, tz string, hour int, hide bool) {
	t.Helper()
	n := store.DefaultNotifySettings
	n.Timezone, n.EmailHour, n.HidePreviews = tz, hour, hide
	if _, err := e.Store.SetNotifySettings(context.Background(), m.ID, n); err != nil {
		t.Fatal(err)
	}
}

func to(f *mail.Fake, addr string) []mail.Message {
	var out []mail.Message
	for _, m := range f.Sent() {
		if m.To == addr {
			out = append(out, m)
		}
	}
	return out
}

func unemailed(t *testing.T, e *tu.Env, m store.Member) int {
	t.Helper()
	items, err := e.Store.PendingNotifications(context.Background(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, it := range items {
		if it.EmailedAt == nil {
			n++
		}
	}
	return n
}

// utc is 2026-11-20 at h:mm UTC (Berlin is UTC+1 then).
func utc(h, m int) time.Time { return time.Date(2026, 11, 20, h, m, 0, 0, time.UTC) }

func TestDigestOncePerLocalDay(t *testing.T) {
	e, clk, f, svc := setup(t, utc(12, 0))
	ctx := context.Background()
	alex, blake := e.Member("alex"), e.Member("blake")
	settings(t, e, blake, "Europe/Berlin", 18, false)
	rm := e.Room(alex, "Studio", blake)
	a := e.As(alex)
	a.Post(rm.Slug, "@blake the first thing")
	a.Post(rm.Slug, "@blake **and** a second thing")

	// 16:59 UTC is 17:59 in Berlin: not yet.
	clk.set(utc(16, 59))
	if n := svc.RunOnce(ctx); n != 0 {
		t.Fatalf("sent %d before the hour", n)
	}
	// 17:00 UTC is 18:00 in Berlin.
	clk.set(utc(17, 0))
	if n := svc.RunOnce(ctx); n != 1 {
		t.Fatalf("at the hour: sent %d, want 1", n)
	}
	got := to(f, blake.Email)
	if len(got) != 1 {
		t.Fatalf("%d emails to blake", len(got))
	}
	m := got[0]
	if m.Subject != "2 unread messages in #"+rm.Slug {
		t.Fatalf("subject %q", m.Subject)
	}
	for _, want := range []string{"Alex", "the first thing", "and a second thing", "13:00", "Europe/Berlin", "https://agora.example/r/" + rm.Slug, "Open #" + rm.Slug, "/settings/profile#p-notify", "/unsubscribe/e1."} {
		if !strings.Contains(m.Text, want) || !strings.Contains(m.HTML, want) {
			t.Errorf("email lacks %q:\n%s", want, m.Text)
		}
	}
	if strings.Contains(m.Text, "**") {
		t.Errorf("Markdown markers in the preview:\n%s", m.Text)
	}
	if m.Header["List-Unsubscribe-Post"] != "List-Unsubscribe=One-Click" || !strings.HasPrefix(m.Header["List-Unsubscribe"], "<https://agora.example/unsubscribe/e1.") {
		t.Fatalf("unsubscribe headers: %v", m.Header)
	}
	if n := unemailed(t, e, blake); n != 0 {
		t.Fatalf("%d items not marked emailed", n)
	}
	// Items stay uncleared until blake returns.
	if items, _ := e.Store.PendingNotifications(ctx, blake.ID); len(items) != 2 {
		t.Fatalf("%d pending after the email, want 2 (still uncleared)", len(items))
	}
	if d, _ := e.Store.LastDigestDate(ctx, blake.ID); d != "2026-11-20" {
		t.Fatalf("last_digest_local_date = %q", d)
	}

	// A new message later the same evening waits for tomorrow.
	clk.set(utc(19, 0))
	a.Post(rm.Slug, "@blake a third thing")
	if n := svc.RunOnce(ctx); n != 0 {
		t.Fatalf("a second email the same local day: %d", n)
	}
	// 23:30 UTC is already the 21st in Berlin, but before 18:00 there.
	clk.set(utc(23, 30))
	if n := svc.RunOnce(ctx); n != 0 {
		t.Fatalf("sent after local midnight but before the hour: %d", n)
	}
	clk.set(utc(17, 0).Add(24 * time.Hour))
	if n := svc.RunOnce(ctx); n != 1 {
		t.Fatalf("next evening: %d, want 1", n)
	}
	got = to(f, blake.Email)
	if len(got) != 2 || got[1].Subject != "1 unread message in #"+rm.Slug || strings.Contains(got[1].Text, "the first thing") ||
		!strings.Contains(got[1].Text, "a third thing") {
		t.Fatalf("second evening: %d emails, %q\n%s", len(got), got[len(got)-1].Subject, got[len(got)-1].Text)
	}
	// The message from yesterday reads with its day.
	if !strings.Contains(got[1].Text, "Fri 20 Nov 20:00") {
		t.Errorf("yesterday's time not dated:\n%s", got[1].Text)
	}
	// Nothing new: no email, ever.
	clk.add(24 * time.Hour)
	if n := svc.RunOnce(ctx); n != 0 {
		t.Fatalf("an email with nothing new: %d", n)
	}
}

func TestDigestSkippedWhenClearedOrActive(t *testing.T) {
	e, clk, f, svc := setup(t, utc(12, 0))
	ctx := context.Background()
	alex, blake := e.Member("alex"), e.Member("blake")
	settings(t, e, blake, "UTC", 18, false)
	rm := e.Room(alex, "Studio", blake)
	a := e.As(alex)

	// Cleared before the hour: nothing to send.
	a.Post(rm.Slug, "@blake are you there")
	e.As(blake).Do("POST", "/api/v1/notifications/clear", nil).Expect(t, http.StatusOK)
	clk.set(utc(18, 0))
	if n := svc.RunOnce(ctx); n != 0 || len(f.Sent()) != 0 {
		t.Fatalf("emailed cleared items: %d", n)
	}
	if d, _ := e.Store.LastDigestDate(ctx, blake.ID); d != "" {
		t.Fatalf("a skipped digest recorded the date %q", d)
	}

	// Away when the message came, Active at the hour: no email.
	clk.set(utc(18, 5))
	a.Post(rm.Slug, "@blake now?")
	if err := e.Store.SetPresence(ctx, store.NewUUID(), blake.ID, true); err != nil {
		t.Fatal(err)
	}
	if n := svc.RunOnce(ctx); n != 0 || len(f.Sent()) != 0 {
		t.Fatalf("emailed an Active person: %d", n)
	}
	// A hidden tab is away; a tab whose heartbeats stopped is gone.
	clk.add(2 * time.Minute)
	if err := e.Store.SetPresence(ctx, store.NewUUID(), blake.ID, false); err != nil {
		t.Fatal(err)
	}
	if n := svc.RunOnce(ctx); n != 1 {
		t.Fatalf("away again (hidden tab, stale visible one): %d, want 1", n)
	}

	// Email turned off: nothing.
	clk.set(utc(18, 0).Add(24 * time.Hour))
	a.Post(rm.Slug, "@blake tomorrow")
	if err := e.Store.SetEmailDigest(ctx, blake.ID, false); err != nil {
		t.Fatal(err)
	}
	if n := svc.RunOnce(ctx); n != 0 {
		t.Fatalf("emailed with email off: %d", n)
	}
}

func TestDigestTimeZonesAndDST(t *testing.T) {
	// The rule itself.
	ny := "America/New_York"
	for _, c := range []struct {
		name string
		now  time.Time
		tz   string
		hour int
		last string
		day  string
		due  bool
	}{
		{"before the hour", time.Date(2026, 7, 1, 21, 59, 0, 0, time.UTC), ny, 18, "", "2026-07-01", false},
		{"at the hour, EDT (UTC-4)", time.Date(2026, 7, 1, 22, 0, 0, 0, time.UTC), ny, 18, "", "2026-07-01", true},
		{"same UTC time in winter is 17:00 EST", time.Date(2026, 12, 1, 22, 0, 0, 0, time.UTC), ny, 18, "", "2026-12-01", false},
		{"at the hour, EST (UTC-5)", time.Date(2026, 12, 1, 23, 0, 0, 0, time.UTC), ny, 18, "", "2026-12-01", true},
		{"already sent today", time.Date(2026, 12, 1, 23, 0, 0, 0, time.UTC), ny, 18, "2026-12-01", "2026-12-01", false},
		{"sent yesterday", time.Date(2026, 12, 1, 23, 0, 0, 0, time.UTC), ny, 18, "2026-11-30", "2026-12-01", true},
		// 8 Mar 2026: 02:00 EST jumps to 03:00 EDT, so 02:xx never happens.
		{"spring forward: 01:59 EST", time.Date(2026, 3, 8, 6, 59, 0, 0, time.UTC), ny, 2, "", "2026-03-08", false},
		{"spring forward: the skipped hour is reached at 03:00 EDT", time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC), ny, 2, "", "2026-03-08", true},
		// 1 Nov 2026: 01:00-02:00 happens twice.
		{"fall back: first 01:00 (EDT)", time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC), ny, 1, "", "2026-11-01", true},
		{"fall back: second 01:00 (EST), already sent", time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC), ny, 1, "2026-11-01", "2026-11-01", false},
		{"no time zone is UTC", time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC), "", 18, "", "2026-12-01", true},
		{"east of UTC: 22:00 NZDT, already sent", time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), "Pacific/Auckland", 18, "2026-12-01", "2026-12-01", false},
		{"east of UTC: 22:00 NZDT, sent yesterday", time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), "Pacific/Auckland", 18, "2026-11-30", "2026-12-01", true},
		{"east of UTC: 11:00 UTC on 30 Nov is 00:00 on 1 Dec", time.Date(2026, 11, 30, 11, 0, 0, 0, time.UTC), "Pacific/Auckland", 0, "2026-11-30", "2026-12-01", true},
		{"midnight hour", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), "UTC", 0, "2026-11-30", "2026-12-01", true},
	} {
		var last *time.Time
		if c.last != "" {
			d, _ := time.Parse(time.DateOnly, c.last)
			last = &d
		}
		day, due := store.DigestDue(c.now, c.tz, c.hour, last)
		if day != c.day || due != c.due {
			t.Errorf("%s: got day %s due %v, want %s %v", c.name, day, due, c.day, c.due)
		}
	}

	// End to end over the spring-forward night, in the person's zone.
	e, clk, f, svc := setup(t, time.Date(2026, 3, 8, 5, 0, 0, 0, time.UTC)) // 00:00 EST
	ctx := context.Background()
	alex, nia := e.Member("alex"), e.Member("nia")
	settings(t, e, nia, ny, 2, false)
	rm := e.Room(alex, "Night", nia)
	e.As(alex).Post(rm.Slug, "@nia overnight")
	clk.set(time.Date(2026, 3, 8, 6, 45, 0, 0, time.UTC)) // 01:45 EST
	if n := svc.RunOnce(ctx); n != 0 {
		t.Fatalf("sent at 01:45 for 02:00: %d", n)
	}
	clk.set(time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC)) // 03:00 EDT
	if n := svc.RunOnce(ctx); n != 1 {
		t.Fatalf("not sent at 03:00 EDT for the skipped 02:00: %d", n)
	}
	if got := to(f, nia.Email); len(got) != 1 || !strings.Contains(got[0].Text, "00:00") || !strings.Contains(got[0].Text, ny) {
		t.Fatalf("email in the person's zone:\n%v", got)
	}
	// Fall back: the hour comes twice, the email once.
	clk.set(time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC)) // 00:00 EDT
	settings(t, e, nia, ny, 1, false)
	e.As(alex).Post(rm.Slug, "@nia autumn")
	clk.set(time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC)) // first 01:00 (EDT)
	if n := svc.RunOnce(ctx); n != 1 {
		t.Fatalf("first 01:00: %d", n)
	}
	e.As(alex).Post(rm.Slug, "@nia again")
	clk.set(time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC)) // second 01:00 (EST)
	if n := svc.RunOnce(ctx); n != 0 {
		t.Fatalf("second 01:00 sent another: %d", n)
	}

	// A changed time zone is used at once (read at run time, not stored as
	// an offset).
	settings(t, e, nia, "Asia/Tokyo", 18, false) // 06:00 UTC is 15:00 in Tokyo
	if n := svc.RunOnce(ctx); n != 0 {
		t.Fatalf("sent before 18:00 Tokyo: %d", n)
	}
	clk.set(time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC))
	if n := svc.RunOnce(ctx); n != 1 {
		t.Fatalf("not sent at 18:00 Tokyo: %d", n)
	}
}

func TestDigestHidesPreviews(t *testing.T) {
	e, clk, f, svc := setup(t, utc(12, 0))
	ctx := context.Background()
	alex, blake := e.Member("alex"), e.Member("blake")
	settings(t, e, blake, "UTC", 18, true)
	rm := e.Room(alex, "Studio", blake)
	e.As(alex).Post(rm.Slug, "@blake the secret launch date is Tuesday")
	clk.set(utc(18, 0))
	if n := svc.RunOnce(ctx); n != 1 {
		t.Fatalf("sent %d", n)
	}
	m := to(f, blake.Email)[0]
	if strings.Contains(m.Text, "secret") || strings.Contains(m.HTML, "secret") {
		t.Fatalf("preview shown with hide_previews on:\n%s", m.Text)
	}
	if !strings.Contains(m.Text, "Alex") || !strings.Contains(m.Text, "#"+rm.Slug) || !strings.Contains(m.Text, "previews are hidden") {
		t.Fatalf("sender and room missing:\n%s", m.Text)
	}
}

func TestDigestNeverEmailsAgentsOrBadAddresses(t *testing.T) {
	e, clk, f, svc := setup(t, utc(12, 0))
	ctx := context.Background()
	alex, robo, nomail, evil := e.Member("alex"), e.Member("robo"), e.Member("nomail"), e.Member("evil")
	rm := e.Room(alex, "Studio", robo, nomail, evil)
	e.As(alex).Post(rm.Slug, "@robo @nomail @evil hello")
	for _, m := range []store.Member{robo, nomail, evil} {
		if n := unemailed(t, e, m); n != 1 {
			t.Fatalf("%s has %d items, want 1", m.Handle, n)
		}
	}
	// robo becomes an agent with items already waiting (agents never get
	// items, but the job must not trust that); nomail has no address; evil's
	// address would inject a header.
	if _, err := e.Pool.Exec(ctx, `UPDATE members SET kind = 'agent', owner_id = $2 WHERE id = $1`, robo.ID, alex.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Pool.Exec(ctx, `UPDATE members SET email = '' WHERE id = $1`, nomail.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Pool.Exec(ctx, `UPDATE members SET email = $2 WHERE id = $1`, evil.ID, "evil@example.test\r\nBcc: all@example.test"); err != nil {
		t.Fatal(err)
	}
	clk.set(utc(18, 0))
	if n := svc.RunOnce(ctx); n != 0 || len(f.Sent()) != 0 {
		t.Fatalf("emailed an agent or a bad address: %d %+v", n, f.Sent())
	}
	// An agent can't turn the email on or off either.
	if err := e.Store.SetEmailDigest(ctx, robo.ID, true); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("SetEmailDigest on an agent: %v", err)
	}
}

func TestDigestContentGroupsAndCaps(t *testing.T) {
	e, clk, f, svc := setup(t, utc(12, 0))
	ctx := context.Background()
	alex, sam, blake := e.Member("alex"), e.Member("sam"), e.Member("blake")
	settings(t, e, blake, "UTC", 18, false)
	general := e.Room(alex, "General", blake, sam)
	hw := e.Room(sam, "Hardware", blake)
	for i := 0; i < 15; i++ {
		e.As(alex).Post(general.Slug, "@blake general "+strconv.Itoa(i))
		clk.add(time.Minute)
	}
	for i := 0; i < 10; i++ {
		e.As(sam).Post(hw.Slug, "@blake hardware "+strconv.Itoa(i))
		clk.add(time.Minute)
	}
	// One in a room pending deletion (0032) stays out.
	gone := e.Room(alex, "Gone", blake)
	e.As(alex).Post(gone.Slug, "@blake soon deleted")
	if _, err := e.Pool.Exec(ctx, `UPDATE rooms SET status = 'pending_delete' WHERE id = $1`, gone.ID); err != nil {
		t.Fatal(err)
	}
	clk.set(utc(18, 0))
	if n := svc.RunOnce(ctx); n != 1 {
		t.Fatalf("sent %d", n)
	}
	m := to(f, blake.Email)[0]
	if m.Subject != "You have 25 unread messages" {
		t.Fatalf("subject %q", m.Subject)
	}
	gi, hi := strings.Index(m.Text, "#"+general.Slug), strings.Index(m.Text, "#"+hw.Slug)
	if gi < 0 || hi < gi || !strings.Contains(m.Text, "general 14") || !strings.Contains(m.Text, "hardware 4") ||
		strings.Contains(m.Text, "hardware 5") || !strings.Contains(m.Text, "And 5 more messages.") || strings.Contains(m.Text, "soon deleted") {
		t.Fatalf("grouping and cap:\n%s", m.Text)
	}
	if !strings.Contains(m.Text, "in 2 rooms") || !strings.Contains(m.Text, "Open Agora: https://agora.example/") {
		t.Fatalf("lede or link:\n%s", m.Text)
	}
	// All 25 are emailed, the 5 not listed too (they were counted).
	if n := unemailed(t, e, blake); n != 0 {
		t.Fatalf("%d items left unemailed", n)
	}
}

func TestDigestFailedSendIsRetried(t *testing.T) {
	e, clk, f, svc := setup(t, utc(12, 0))
	ctx := context.Background()
	alex, blake := e.Member("alex"), e.Member("blake")
	settings(t, e, blake, "UTC", 18, false)
	rm := e.Room(alex, "Studio", blake)
	e.As(alex).Post(rm.Slug, "@blake hi")
	clk.set(utc(18, 0))
	f.SetErr(errors.New("421 try again later"))
	if n := svc.RunOnce(ctx); n != 0 {
		t.Fatalf("counted a failed send: %d", n)
	}
	if d, _ := e.Store.LastDigestDate(ctx, blake.ID); d != "" || unemailed(t, e, blake) != 1 {
		t.Fatalf("a failed send marked things: date %q", d)
	}
	f.SetErr(nil)
	clk.add(15 * time.Minute)
	if n := svc.RunOnce(ctx); n != 1 || len(to(f, blake.Email)) != 1 {
		t.Fatalf("retry: %d", n)
	}
}

func TestDigestTwoProcessesSendOnce(t *testing.T) {
	e, clk, f, svc := setup(t, utc(12, 0))
	ctx := context.Background()
	alex := e.Member("alex")
	var people []store.Member
	for i := 0; i < 6; i++ {
		p := e.Member("p" + strconv.Itoa(i))
		settings(t, e, p, "UTC", 18, false)
		people = append(people, p)
	}
	rm := e.Room(alex, "Studio", people...)
	e.As(alex).Post(rm.Slug, "@p0 @p1 @p2 @p3 @p4 @p5 everyone")
	clk.set(utc(18, 0))
	other := *svc
	var wg sync.WaitGroup
	var total atomic.Int64
	for _, s := range []*digest.Service{svc, &other} {
		wg.Add(1)
		go func(s *digest.Service) {
			defer wg.Done()
			total.Add(int64(s.RunOnce(ctx)))
		}(s)
	}
	wg.Wait()
	if total.Load() != 6 || len(f.Sent()) != 6 {
		t.Fatalf("two processes sent %d (%d emails), want 6", total.Load(), len(f.Sent()))
	}
}

// Emails already sent carry these links: the tokens are what Agora made
// before it used Kampanile (0119), and must verify and stay byte-identical.
func TestUnsubscribeTokensUnchanged(t *testing.T) {
	key := digest.UnsubscribeKey([]byte("fixture cookie key, 32 bytes....."))
	for id, tok := range map[string]string{
		"0b6f7c1e-2a44-4d1e-9a51-6c1d2f3e4a5b": "e1.MGI2ZjdjMWUtMmE0NC00ZDFlLTlhNTEtNmMxZDJmM2U0YTVi.e6jQi4l9Wc6PMi4ecjVhR-sTOes",
		"ffffffff-ffff-4fff-bfff-ffffffffffff": "e1.ZmZmZmZmZmYtZmZmZi00ZmZmLWJmZmYtZmZmZmZmZmZmZmZm.jWP1sLHX2Lehn2qag_ZJpfMFMU0",
	} {
		if got, ok := digest.Verify(key, tok); !ok || got != id {
			t.Errorf("%s: verified as %q, %v", id, got, ok)
		}
		if got := digest.Token(key, id); got != tok {
			t.Errorf("%s: now %s, was %s", id, got, tok)
		}
		if _, ok := digest.Verify(digest.UnsubscribeKey([]byte("another key")), tok); ok {
			t.Errorf("%s: verified with another key", id)
		}
	}
	// The one-click headers of every evening email.
	s := &digest.Service{BaseURL: "https://agora.example/", Key: key}
	h := s.Message(store.DigestBatch{MemberID: "0b6f7c1e-2a44-4d1e-9a51-6c1d2f3e4a5b", Location: time.UTC}, time.Now()).Header
	link := "https://agora.example/unsubscribe/e1.MGI2ZjdjMWUtMmE0NC00ZDFlLTlhNTEtNmMxZDJmM2U0YTVi.e6jQi4l9Wc6PMi4ecjVhR-sTOes"
	if len(h) != 3 || h["List-Unsubscribe"] != "<"+link+">" || h["List-Unsubscribe-Post"] != "List-Unsubscribe=One-Click" || h["Auto-Submitted"] != "auto-generated" {
		t.Errorf("headers %v", h)
	}
}
