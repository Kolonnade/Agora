package web

import (
	"fmt"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
	webroot "github.com/Kolonnade/Agora/web"
)

// cssRule is one style rule: its selectors, its declarations, and the
// at-rule it sits in ("" at the top level).
type cssRule struct {
	At        string
	Selectors []string
	Decls     map[string]string
	Body      string // the declarations as written
}

var cssComment = regexp.MustCompile(`(?s)/\*.*?\*/`)

// parseCSS is just enough of a CSS parser for agora.css: rules, one level of
// @media or @supports around them, and @font-face blocks.
func parseCSS(t *testing.T, src string) []cssRule {
	t.Helper()
	src = cssComment.ReplaceAllString(src, "")
	var rules []cssRule
	var at []string
	for {
		i := strings.IndexAny(src, "{}")
		if i < 0 {
			if strings.TrimSpace(src) != "" {
				t.Fatalf("css: trailing %q", clip(src))
			}
			return rules
		}
		prelude := strings.TrimSpace(src[:i])
		if src[i] == '}' {
			if len(at) == 0 {
				t.Fatalf("css: unbalanced } near %q", clip(src[i:]))
			}
			at = at[:len(at)-1]
			src = src[i+1:]
			continue
		}
		if strings.HasPrefix(prelude, "@media") || strings.HasPrefix(prelude, "@supports") || strings.HasPrefix(prelude, "@keyframes") {
			at = append(at, prelude)
			src = src[i+1:]
			continue
		}
		end := strings.IndexByte(src[i:], '}')
		if end < 0 {
			t.Fatalf("css: unclosed rule %q", prelude)
		}
		body := src[i+1 : i+end]
		src = src[i+end+1:]
		r := cssRule{Decls: map[string]string{}, Body: body}
		if len(at) > 0 {
			r.At = at[len(at)-1]
		}
		for _, s := range strings.Split(prelude, ",") {
			r.Selectors = append(r.Selectors, strings.Join(strings.Fields(s), " "))
		}
		for _, d := range strings.Split(body, ";") {
			k, v, ok := strings.Cut(d, ":")
			if ok {
				r.Decls[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		}
		rules = append(rules, r)
	}
}

// themeTokens are the color tokens every theme defines, light and dark.
var themeTokens = []string{
	"--bg-page", "--bg-panel", "--bg-subtle", "--bg-header", "--bg-sidebar",
	"--text", "--text-muted", "--text-faint",
	"--border", "--border-strong",
	"--accent", "--accent-hover", "--accent-text", "--accent-subtle", "--accent-dim",
	"--agent", "--agent-subtle",
	"--info", "--info-subtle", "--warning", "--warning-subtle",
	"--danger", "--danger-hover", "--danger-text", "--danger-subtle",
	"--scrim", "--shadow", "--shadow-up",
}

// themePalettes finds each theme's light, dark and system-dark blocks.
func themePalettes(t *testing.T, rules []cssRule) map[string][3]map[string]string {
	t.Helper()
	out := map[string][3]map[string]string{}
	for _, key := range themeKeys() {
		var p [3]map[string]string
		light := `[data-theme="` + key + `"]`
		dark := light + `[data-appearance="dark"]`
		system := light + `:not([data-appearance="light"])`
		for _, r := range rules {
			for i, sel := range []string{light, dark, system} {
				if !slices.Contains(r.Selectors, sel) {
					continue
				}
				wantAt := ""
				if i == 2 {
					wantAt = "@media (prefers-color-scheme: dark)"
				}
				if r.At != wantAt {
					t.Errorf("%s is inside %q, want %q", sel, r.At, wantAt)
				}
				if p[i] != nil {
					t.Errorf("%s is defined twice", sel)
				}
				p[i] = r.Decls
			}
		}
		for i, sel := range []string{light, dark, system} {
			if p[i] == nil {
				t.Fatalf("theme %s: no %s block", key, sel)
			}
		}
		out[key] = p
	}
	return out
}

func themeKeys() []string {
	s, _ := store.PrefSettingByKey("theme")
	var keys []string
	for _, v := range s.Values {
		keys = append(keys, v.Value)
	}
	return keys
}

func hexLuminance(t *testing.T, hex string) float64 {
	t.Helper()
	if len(hex) != 7 || hex[0] != '#' {
		t.Fatalf("not a #RRGGBB color: %q", hex)
	}
	var c [3]float64
	for i := range c {
		n, err := strconv.ParseUint(hex[1+2*i:3+2*i], 16, 8)
		if err != nil {
			t.Fatalf("bad color %q", hex)
		}
		v := float64(n) / 255
		if v <= 0.04045 {
			v /= 12.92
		} else {
			v = math.Pow((v+0.055)/1.055, 2.4)
		}
		c[i] = v
	}
	return 0.2126*c[0] + 0.7152*c[1] + 0.0722*c[2]
}

// contrast is the WCAG contrast ratio of two #RRGGBB colors.
func contrast(t *testing.T, a, b string) float64 {
	la, lb := hexLuminance(t, a), hexLuminance(t, b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// TestThemeContrast parses agora.css and checks every theme (issue 0031):
// each of the five themes has a light block, a dark block and the same dark
// block under prefers-color-scheme; each defines every color token; every
// text and background pairing is WCAG AA; and no rule outside the theme
// blocks writes a hex color.
func TestThemeContrast(t *testing.T) {
	b, err := fs.ReadFile(webroot.Files, "static/css/agora.css")
	if err != nil {
		t.Fatal(err)
	}
	rules := parseCSS(t, string(b))
	themes := themePalettes(t, rules)
	if len(themes) != 5 {
		t.Fatalf("%d themes, want 5", len(themes))
	}

	// Every color token a component uses is one every theme defines.
	used := map[string]bool{}
	for _, m := range regexp.MustCompile(`var\((--[a-z0-9-]+)`).FindAllStringSubmatch(string(b), -1) {
		used[m[1]] = true
	}
	var root map[string]string
	for _, r := range rules {
		if r.At == "" && slices.Equal(r.Selectors, []string{":root"}) {
			root = r.Decls
		}
	}
	for tok := range used {
		if _, ok := root[tok]; !ok && !slices.Contains(themeTokens, tok) {
			t.Errorf("%s is used but defined neither on :root nor in the themes", tok)
		}
	}
	for _, tok := range themeTokens {
		if _, ok := root[tok]; ok {
			t.Errorf("%s is a theme color but also set on :root", tok)
		}
	}

	hex := regexp.MustCompile(`#[0-9A-Fa-f]{3,8}\b`)
	themeRule := func(r cssRule) bool {
		for _, s := range r.Selectors {
			if strings.HasPrefix(s, "[data-theme=") || strings.HasPrefix(s, ":root:not([data-theme])") {
				return true
			}
		}
		return false
	}
	for _, r := range rules {
		if themeRule(r) {
			continue
		}
		if m := hex.FindString(r.Body); m != "" {
			t.Errorf("%s writes the hex color %s outside the theme blocks", strings.Join(r.Selectors, ", "), m)
		}
	}

	// Phosphor is also the palette with no data-theme at all.
	for _, r := range rules {
		if slices.Contains(r.Selectors, `[data-theme="phosphor"]`) && !slices.Contains(r.Selectors, `:root:not([data-theme])`) {
			t.Errorf("Phosphor's light block does not cover a page without data-theme")
		}
		if slices.Contains(r.Selectors, `[data-theme="phosphor"]:not([data-appearance="light"])`) && !slices.Contains(r.Selectors, `:root:not([data-theme]):not([data-appearance="light"])`) {
			t.Errorf("Phosphor's system-dark block does not cover a page without data-theme")
		}
	}

	bgs := []string{"--bg-page", "--bg-panel", "--bg-subtle", "--bg-header", "--bg-sidebar"}
	texts := []string{"--text", "--text-muted", "--text-faint", "--accent", "--agent", "--info", "--warning", "--danger"}
	for _, key := range themeKeys() {
		p := themes[key]
		if !maps.Equal(p[1], p[2]) {
			t.Errorf("%s: the dark block and the prefers-color-scheme block differ", key)
		}
		for i, mode := range []string{"light", "dark"} {
			pal := p[i]
			name := key + " " + mode
			missing := false
			for _, tok := range themeTokens {
				if pal[tok] == "" {
					t.Errorf("%s: %s is not defined", name, tok)
					missing = true
				}
			}
			if len(pal) != len(themeTokens) {
				t.Errorf("%s: %d declarations, want the %d color tokens", name, len(pal), len(themeTokens))
			}
			if missing {
				continue
			}
			lowest, lowestWhat := math.Inf(1), ""
			check := func(fg, bg string, min float64) {
				c := contrast(t, pal[fg], pal[bg])
				what := fmt.Sprintf("%s on %s", fg, bg)
				if c < min {
					t.Errorf("%s: %s is %.2f:1 (%s on %s), want at least %.1f:1", name, what, c, pal[fg], pal[bg], min)
				}
				if min == 4.5 && c < lowest {
					lowest, lowestWhat = c, what
				}
			}
			for _, fg := range texts {
				for _, bg := range bgs {
					check(fg, bg, 4.5)
				}
			}
			for _, s := range []string{"--accent", "--agent", "--info", "--warning", "--danger"} {
				check(s, s+"-subtle", 4.5)
			}
			check("--text", "--accent-subtle", 4.5)
			check("--accent-text", "--accent", 4.5)
			check("--accent-text", "--accent-hover", 4.5)
			check("--danger-text", "--danger", 4.5)
			check("--danger-text", "--danger-hover", 4.5)
			check("--border-strong", "--bg-panel", 3)
			check("--border-strong", "--bg-page", 3)
			check("--border-strong", "--bg-sidebar", 3) // scrollbars (0264)
			t.Logf("%-14s lowest text contrast %.2f:1 (%s)", name, lowest, lowestWhat)
		}
	}

	// Phosphor is today's palette, unchanged.
	ph := themes["phosphor"]
	for tok, want := range map[string]string{"--bg-page": "#F4F6F3", "--text": "#10140F", "--accent": "#2A720A", "--agent": "#9C4222", "--border-strong": "#7B8B73"} {
		if ph[0][tok] != want {
			t.Errorf("phosphor light %s = %s, want %s", tok, ph[0][tok], want)
		}
	}
	for tok, want := range map[string]string{"--bg-page": "#0A0D0B", "--text": "#E8F0E8", "--accent": "#68FF23", "--agent": "#F0906A", "--border-strong": "#5A7560"} {
		if ph[1][tok] != want {
			t.Errorf("phosphor dark %s = %s, want %s", tok, ph[1][tok], want)
		}
	}
}

// TestThemeSetting checks a person's theme is chosen on the profile page,
// stored in prefs and rendered on <html> of every page they see, so the
// first paint is in their colors.
func TestThemeSetting(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "colors")
	e.addMember(slug, e.alex, e.mina)

	// The default: Phosphor, following the device.
	expect(t, e.get("/r/"+slug, e.alex), 200, `<html lang="en" data-theme="phosphor" data-appearance="system">`, `<meta name="color-scheme" content="light dark">`)
	body := expect(t, e.get("/settings/profile", e.alex), 200, "Theme", `name="theme" value="phosphor" checked`, `name="appearance" value="system" checked`)
	for _, k := range themeKeys() {
		for _, mode := range []string{"light", "dark"} {
			sw := `<span class="theme-swatch" data-theme="` + k + `" data-appearance="` + mode + `">`
			if !strings.Contains(body, sw) {
				t.Errorf("profile lacks the %s %s swatch", k, mode)
			}
		}
	}

	// The theme form posts only its own settings: the send key stays.
	w := e.post("/settings/profile/prefs", e.alex, url.Values{"theme": {"amber"}, "appearance": {"dark"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings/profile?done=theme#p-theme" {
		t.Fatalf("save: %d %q %s", w.Code, w.Header().Get("Location"), clip(w.Body.String()))
	}
	expect(t, e.get("/settings/profile?done=theme", e.alex), 200, "Theme saved.", `name="theme" value="amber" checked`, `name="appearance" value="dark" checked`,
		`name="send_key" value="mod" checked`)
	for _, p := range []string{"/r/" + slug, "/r/" + slug + "/tasks", "/settings/keys", "/agents"} {
		expect(t, e.get(p, e.alex), 200, `<html lang="en" data-theme="amber" data-appearance="dark">`, `<meta name="color-scheme" content="dark">`)
	}
	prefs, err := e.st.Prefs(t.Context(), e.alex.ID)
	if err != nil || prefs.Theme != "amber" || prefs.Appearance != "dark" || prefs.SendKey != "mod" {
		t.Fatalf("stored prefs %+v %v", prefs, err)
	}

	// The send-key form leaves the theme alone.
	if w := e.post("/settings/profile/prefs", e.alex, url.Values{"send_key": {"enter"}, "send_key_touch": {"button"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("send key: %d", w.Code)
	}
	expect(t, e.get("/r/"+slug, e.alex), 200, `data-theme="amber" data-appearance="dark"`, `data-send-key="enter"`)
	if w := e.post("/settings/profile/prefs", e.alex, url.Values{"appearance": {"light"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("appearance: %d", w.Code)
	}
	expect(t, e.get("/r/"+slug, e.alex), 200, `data-theme="amber" data-appearance="light"`, `<meta name="color-scheme" content="light">`)

	// Someone else, and a signed-out visitor, keep the default.
	expect(t, e.get("/r/"+slug, e.mina), 200, `data-theme="phosphor" data-appearance="system"`)
	expect(t, e.get("/", store.Member{}), 200, `data-theme="phosphor" data-appearance="system"`)

	// Nonsense is refused and changes nothing.
	for _, f := range []url.Values{{"theme": {"neon"}}, {"appearance": {"auto"}}, {"theme": {`amber" onload="x`}}} {
		if w := e.post("/settings/profile/prefs", e.alex, f); w.Code < 400 {
			t.Errorf("%v saved: %d", f, w.Code)
		}
	}
	expect(t, e.get("/r/"+slug, e.alex), 200, `data-theme="amber" data-appearance="light"`)
}
