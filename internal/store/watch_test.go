package store

import (
	"strings"
	"testing"
)

// Watch links (0182) are http or https URLs to a tailnet host, at most 512
// bytes, with no other scheme, user info, spaces or control characters.
func TestCleanWatchURL(t *testing.T) {
	ok := []string{
		"",
		"https://gordon.tail1234.ts.net:8443/#/t/abc123/observer",
		"https://GORDON.tail1234.ts.net/#/t/abc/observer",
		"http://gordon.tail1234.ts.net:8080/",
		"https://gordon:8443/#/t/abc/observer",
		"https://100.101.102.103:8443/#/t/abc/observer",
		"https://[fd7a:115c:a1e0::1]:8443/#/t/abc/observer",
		"https://gordon.tail1234.ts.net./#/t/x/observer",
	}
	for _, s := range ok {
		got, err := CleanWatchURL(s)
		if err != nil || got != s {
			t.Errorf("CleanWatchURL(%q) = %q, %v; want it accepted unchanged", s, got, err)
		}
	}
	bad := []string{
		"javascript:alert(1)",
		"JavaScript:alert(1)//gordon.tail1234.ts.net",
		"data:text/html,<script>alert(1)</script>",
		"vbscript:msgbox",
		"file:///etc/passwd",
		"ftp://gordon.tail1234.ts.net/",
		"//gordon.tail1234.ts.net/",
		"/t/abc/observer",
		"https:gordon.tail1234.ts.net",
		"https://example.com/#/t/abc/observer",
		"https://evil.ts.net.example.com/",
		"https://ts.net/",
		"https://tail1234.ts.net.evil/",
		"https://localhost:8443/",
		"https://8.8.8.8/",
		"https://192.168.1.10:8443/",
		"https://[2001:db8::1]/",
		"https://user:pass@gordon.tail1234.ts.net/",
		"https://gordon.tail1234.ts.net/ x",
		"https://gordon.tail1234.ts.net/\nx",
		"https://gordon.tail1234.ts.net/\"onmouseover=\"x",
		"https://gördon.tail1234.ts.net/",
		"https://-bad.tail1234.ts.net/",
		"https://gordon.tail1234.ts.net/#/t/" + strings.Repeat("a", 512),
	}
	for _, s := range bad {
		if got, err := CleanWatchURL(s); err == nil {
			t.Errorf("CleanWatchURL(%q) = %q; want an error", s, got)
		}
	}
}

// Tailor gives watch_url to the agent's owner, as a person, while the run
// is running, and to no one else.
func TestTailorWatchURL(t *testing.T) {
	e := StatusEntry{State: "running", SubjectOwnerID: "owner", RoomOwnerID: "roomowner", ShareSteps: true,
		RunWatchURL: "https://gordon.tail1234.ts.net/#/t/a/observer"}
	if got := e.Tailor("owner", true).WatchURL; got != e.RunWatchURL {
		t.Errorf("owner: watch_url = %q", got)
	}
	for _, v := range []struct {
		person   string
		isPerson bool
	}{{"other", true}, {"roomowner", true}, {"owner", false}, {"", true}} {
		if got := e.Tailor(v.person, v.isPerson).WatchURL; got != "" {
			t.Errorf("viewer %+v: watch_url = %q, want none", v, got)
		}
	}
	for _, st := range []string{"queued", "stopped", "failed"} {
		e.State = st
		if got := e.Tailor("owner", true).WatchURL; got != "" {
			t.Errorf("state %s: watch_url = %q, want none", st, got)
		}
	}
}
