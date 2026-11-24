package web

import (
	"io/fs"
	"regexp"
	"sort"
	"testing"

	webroot "github.com/Kolonnade/Agora/web"
)

// TestAgoraJSCallsOnlyDefinedFunctions catches a call to a function that
// no longer exists. agora.js is one IIFE: a ReferenceError at load stops
// everything after it, the live stream included. #0101 replaced
// loadActiveRuns with loadRoomStatus but left one call at the bottom, so
// connect() never ran: rooms never got live events, and an idle tab never
// moved to a new build. Only the Chromium UI tests caught it.
//
// Every bare call foo(...) must name a function, var or parameter declared
// in the file, or a browser global listed here.
func TestAgoraJSCallsOnlyDefinedFunctions(t *testing.T) {
	b, err := fs.ReadFile(webroot.Files, "static/js/agora.js")
	if err != nil {
		t.Fatal(err)
	}
	unknown := undefinedCalls(string(b))
	if len(unknown) > 0 {
		t.Errorf("agora.js calls functions it never defines (a ReferenceError stops the page's script): %v", unknown)
	}
}

func TestUndefinedCallsFindsAStaleCall(t *testing.T) {
	src := `(function () {
  function loadRoomStatus() {}
  var api = function (method, cb) { cb(); };
  // loadActiveRuns() in a comment is fine
  var s = 'loadActiveRuns()';
  loadRoomStatus(); api('GET', function () {}); parseInt('1', 10);
  loadActiveRuns();
})();`
	got := undefinedCalls(src)
	if len(got) != 1 || got[0] != "loadActiveRuns" {
		t.Fatalf("undefinedCalls = %v, want [loadActiveRuns]", got)
	}
}

var (
	jsLineComment  = regexp.MustCompile(`//[^\n]*`)
	jsBlockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	jsSingleQuoted = regexp.MustCompile(`'(?:\\.|[^'\\\n])*'`)
	jsDoubleQuoted = regexp.MustCompile(`"(?:\\.|[^"\\\n])*"`)
	jsFuncName     = regexp.MustCompile(`\bfunction\s+([A-Za-z_$][\w$]*)`)
	jsVarName      = regexp.MustCompile(`\bvar\s+([A-Za-z_$][\w$]*)`)
	jsParams       = regexp.MustCompile(`\bfunction\s*[\w$]*\s*\(([^)]*)\)`)
	jsParamName    = regexp.MustCompile(`[A-Za-z_$][\w$]*`)
	jsBareCall     = regexp.MustCompile(`(^|[^\w$.])([A-Za-z_$][\w$]*)\s*\(`)
)

// jsGlobals are the browser and language globals agora.js calls bare.
var jsGlobals = map[string]bool{
	"Array": true, "Date": true, "Error": true, "Event": true, "Promise": true, "RegExp": true,
	"String": true, "Number": true, "Boolean": true, "Object": true, "XMLHttpRequest": true,
	"setTimeout": true, "clearTimeout": true, "setInterval": true, "clearInterval": true,
	"requestAnimationFrame": true, "encodeURIComponent": true, "decodeURIComponent": true,
	"isNaN": true, "parseInt": true, "parseFloat": true,
	// keywords followed by a parenthesis
	"if": true, "for": true, "while": true, "switch": true, "function": true, "return": true,
	"catch": true, "typeof": true, "new": true, "in": true, "delete": true, "void": true,
}

// undefinedCalls returns the names called bare in src that src never
// declares (a rough scan: comments and string literals are dropped first).
func undefinedCalls(src string) []string {
	s := jsBlockComment.ReplaceAllString(src, "")
	s = jsLineComment.ReplaceAllString(s, "")
	s = jsSingleQuoted.ReplaceAllString(s, "''")
	s = jsDoubleQuoted.ReplaceAllString(s, `""`)
	declared := map[string]bool{}
	for _, m := range jsFuncName.FindAllStringSubmatch(s, -1) {
		declared[m[1]] = true
	}
	for _, m := range jsVarName.FindAllStringSubmatch(s, -1) {
		declared[m[1]] = true
	}
	for _, m := range jsParams.FindAllStringSubmatch(s, -1) {
		for _, p := range jsParamName.FindAllString(m[1], -1) {
			declared[p] = true
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, m := range jsBareCall.FindAllStringSubmatch(s, -1) {
		name := m[2]
		if declared[name] || jsGlobals[name] || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
