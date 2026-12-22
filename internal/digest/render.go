package digest

import (
	"bytes"
	"html/template"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Kampanile/push"
	"github.com/Kolonnade/Kampanile/schedule"
)

// MaxItems is about how many messages one email lists; the rest are
// counted ("And 4 more messages.").
const MaxItems = 20

// PreviewRunes is about how long a message preview is.
const PreviewRunes = 160

// Content is a rendered email.
type Content struct {
	Subject string
	HTML    string
	Text    string
}

type viewItem struct {
	Sender  string
	Via     string
	When    string
	ISO     string
	Preview string
}

type viewRoom struct {
	Slug  string
	Name  string // shown when it differs from the slug
	Items []viewItem
}

type view struct {
	Title     string
	Lede      string
	Rooms     []viewRoom
	More      string
	OpenURL   string
	OpenLabel string
	Settings  string
	Unsub     string
	Zone      string
	Hidden    bool
}

// Subject is the email's subject: "You have 3 unread messages", or
// "3 unread messages in #general" when they're all in one room.
func Subject(b store.DigestBatch) string {
	n := len(b.Items)
	if slug, one := oneRoom(b); one {
		return strconv.Itoa(n) + " unread " + plural(n, "message", "messages") + " in #" + slug
	}
	return "You have " + strconv.Itoa(n) + " unread " + plural(n, "message", "messages")
}

func oneRoom(b store.DigestBatch) (string, bool) {
	if len(b.Items) == 0 {
		return "", false
	}
	slug := b.Items[0].RoomSlug
	for _, it := range b.Items[1:] {
		if it.RoomSlug != slug {
			return "", false
		}
	}
	return slug, true
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// Build renders a batch: the items grouped by room, each with its sender,
// time in the person's zone and (unless they hide previews) a short
// preview. base is Agora's origin; unsub the signed unsubscribe link.
func Build(b store.DigestBatch, base, unsub string, now time.Time) Content {
	loc := b.Location
	if loc == nil {
		loc = schedule.Location(b.Timezone)
	}
	v := view{Title: Subject(b), Settings: base + "/settings/profile#p-notify", Unsub: unsub,
		Zone: loc.String(), Hidden: b.HidePreviews, OpenURL: base + "/", OpenLabel: "Open Agora"}
	n := len(b.Items)
	seen := map[string]bool{}
	var order []string
	for _, it := range b.Items {
		if !seen[it.RoomSlug] {
			seen[it.RoomSlug] = true
			order = append(order, it.RoomSlug)
		}
	}
	if slug, one := oneRoom(b); one {
		v.OpenURL, v.OpenLabel = base+"/r/"+url.PathEscape(slug), "Open #"+slug
		v.Lede = strconv.Itoa(n) + " " + plural(n, "message", "messages") + " came in for you in #" + slug + " while you were away."
	} else {
		v.Lede = strconv.Itoa(n) + " " + plural(n, "message", "messages") + " came in for you in " + strconv.Itoa(len(order)) + " rooms while you were away."
	}
	v.Lede += " They stay unread until you open Agora."

	// Group by room, rooms in the order of their first message, listing at
	// most MaxItems messages in all.
	shown := 0
	for _, slug := range order {
		var r viewRoom
		for _, it := range b.Items {
			if it.RoomSlug != slug || shown >= MaxItems {
				continue
			}
			if r.Slug == "" {
				r.Slug = clean(it.RoomSlug)
				if name := clean(it.RoomName); name != "" && !strings.EqualFold(name, it.RoomSlug) {
					r.Name = name
				}
			}
			vi := viewItem{Sender: clean(it.Sender), Via: clean(it.Via), When: When(it.CreatedAt, now, loc), ISO: it.CreatedAt.UTC().Format(time.RFC3339)}
			if !b.HidePreviews {
				vi.Preview = clean(push.Preview(it.Body, PreviewRunes))
			}
			r.Items = append(r.Items, vi)
			shown++
		}
		if len(r.Items) > 0 {
			v.Rooms = append(v.Rooms, r)
		}
	}
	if rest := n - shown; rest > 0 {
		v.More = "And " + strconv.Itoa(rest) + " more " + plural(rest, "message", "messages") + "."
	}

	var h bytes.Buffer
	if err := htmlTmpl.Execute(&h, v); err != nil {
		h.Reset()
		h.WriteString(template.HTMLEscapeString(v.Title))
	}
	return Content{Subject: v.Title, HTML: h.String(), Text: text(v)}
}

// When formats a time as the design system does, in the person's zone:
// "09:31" today, "Wed 18 Nov 09:31" this year, "Wed 18 Nov 2025 09:31"
// otherwise.
func When(t, now time.Time, loc *time.Location) string {
	t, now = t.In(loc), now.In(loc)
	switch {
	case t.Format(time.DateOnly) == now.Format(time.DateOnly):
		return t.Format("15:04")
	case t.Year() == now.Year():
		return t.Format("Mon 2 Jan 15:04")
	default:
		return t.Format("Mon 2 Jan 2006 15:04")
	}
}

// clean drops control and invisible format characters (bidi overrides and
// the like) from untrusted text: message bodies, names and room names come
// from people and agents.
func clean(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s))
}

func text(v view) string {
	var b strings.Builder
	b.WriteString(v.Title + "\n\n" + v.Lede + "\n")
	for _, r := range v.Rooms {
		b.WriteString("\n#" + r.Slug)
		if r.Name != "" {
			b.WriteString(" (" + r.Name + ")")
		}
		b.WriteString("\n")
		for _, it := range r.Items {
			b.WriteString("\n  " + it.Sender)
			if it.Via != "" {
				b.WriteString(" · via " + it.Via)
			}
			b.WriteString(", " + it.When + "\n")
			if it.Preview != "" {
				b.WriteString("  " + it.Preview + "\n")
			}
		}
	}
	if v.More != "" {
		b.WriteString("\n" + v.More + "\n")
	}
	b.WriteString("\n" + v.OpenLabel + ": " + v.OpenURL + "\n")
	b.WriteString("\n-- \nTimes are in " + v.Zone + ".")
	if v.Hidden {
		b.WriteString(" Message previews are hidden, as set in your notification settings.")
	}
	b.WriteString("\nYou get this email once a day at most, when messages are waiting for you.\n")
	b.WriteString("Notification settings: " + v.Settings + "\n")
	b.WriteString("Turn off this email: " + v.Unsub + "\n")
	return b.String()
}

// The HTML version uses inline styles and tables, which is what mail
// clients render; colors are the Phosphor light theme (docs/design.md).
var htmlTmpl = template.Must(template.New("digest").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light">
<title>{{.Title}}</title>
</head>
<body style="margin:0;padding:0;background:#F4F6F3;color:#10140F;font-family:Archivo,-apple-system,'Segoe UI',Helvetica,Arial,sans-serif;font-size:15px;line-height:1.5;">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="background:#F4F6F3;">
<tr><td align="center" style="padding:24px 12px;">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="max-width:600px;background:#FFFFFF;border:1px solid #CFD8CA;border-radius:4px;">
<tr><td style="padding:14px 24px;border-bottom:1px solid #CFD8CA;background:#E1E8DE;font-family:'JetBrains Mono',ui-monospace,Menlo,Consolas,monospace;font-size:13px;color:#4C574A;">agora</td></tr>
<tr><td style="padding:24px 24px 8px 24px;">
<h1 style="margin:0 0 8px 0;font-size:20px;line-height:1.3;font-weight:700;color:#10140F;">{{.Title}}</h1>
<p style="margin:0;color:#4C574A;">{{.Lede}}</p>
</td></tr>
{{range .Rooms}}<tr><td style="padding:16px 24px 0 24px;">
<h2 style="margin:0 0 4px 0;font-size:14px;font-weight:700;font-family:'JetBrains Mono',ui-monospace,Menlo,Consolas,monospace;color:#10140F;">#{{.Slug}}{{if .Name}} <span style="font-family:Archivo,-apple-system,'Segoe UI',Helvetica,Arial,sans-serif;font-weight:400;color:#5A6557;">{{.Name}}</span>{{end}}</h2>
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0">
{{range .Items}}<tr><td style="padding:8px 0;border-top:1px solid #CFD8CA;">
<p style="margin:0;"><strong style="color:#10140F;">{{.Sender}}</strong>{{if .Via}} <span style="color:#9C4222;">· via {{.Via}}</span>{{end}} <span style="color:#5A6557;font-family:'JetBrains Mono',ui-monospace,Menlo,Consolas,monospace;font-size:12px;"><time datetime="{{.ISO}}">{{.When}}</time></span></p>
{{if .Preview}}<p style="margin:2px 0 0 0;color:#10140F;">{{.Preview}}</p>{{end}}
</td></tr>
{{end}}</table>
</td></tr>
{{end}}{{if .More}}<tr><td style="padding:12px 24px 0 24px;color:#4C574A;">{{.More}}</td></tr>
{{end}}<tr><td style="padding:24px;">
<table role="presentation" cellpadding="0" cellspacing="0" border="0"><tr><td style="background:#2A720A;border-radius:4px;">
<a href="{{.OpenURL}}" style="display:inline-block;padding:10px 18px;color:#FFFFFF;text-decoration:none;font-weight:600;">{{.OpenLabel}}</a>
</td></tr></table>
</td></tr>
<tr><td style="padding:16px 24px;border-top:1px solid #CFD8CA;font-size:12px;line-height:1.5;color:#5A6557;">
<p style="margin:0 0 4px 0;">Times are in <span style="font-family:'JetBrains Mono',ui-monospace,Menlo,Consolas,monospace;">{{.Zone}}</span>.{{if .Hidden}} Message previews are hidden, as set in your notification settings.{{end}} You get this email once a day at most, when messages are waiting for you.</p>
<p style="margin:0;"><a href="{{.Settings}}" style="color:#2A720A;">Notification settings</a> · <a href="{{.Unsub}}" style="color:#2A720A;">Turn off this email</a></p>
</td></tr>
</table>
</td></tr>
</table>
</body>
</html>
`))
