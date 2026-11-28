package store

import (
	"strings"
	"testing"
)

func TestCheckDescription(t *testing.T) {
	for in, want := range map[string]string{
		"  Runs the homelab\n and\tdeploys ": "Runs the homelab and deploys",
		"Frontend, Swift, iOS":               "Frontend, Swift, iOS",
		"evil‮gnp text\u0000":                "evilgnp text",
		"ASP.NET and Node.js":                "ASP.NET and Node.js",
		"me@home? no, just me":               "me@home? no, just me",
		"":                                   "",
		strings.Repeat("한", 140):             strings.Repeat("한", 140),
	} {
		got, pe := CheckDescription(in)
		if pe != nil || got != want {
			t.Errorf("CheckDescription(%q) = %q, %v", in, got, pe)
		}
	}
	for _, in := range []string{strings.Repeat("x", 141), "https://example.com", "see www.example.org", "kim.dev", "ask @blake", "@blake knows"} {
		if _, pe := CheckDescription(in); pe == nil || pe.Code != "invalid_description" {
			t.Errorf("CheckDescription(%q) accepted", in)
		}
	}
}
