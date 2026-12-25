package speech

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

var all = []string{"ar", "cs", "de", "en", "es", "fa", "fr", "hi", "it", "ko", "pt", "ru", "uk", "zh"}

func TestPlain(t *testing.T) {
	for in, want := range map[string]string{
		"# Plan\n\nIt **works** in `main.go`, _really_.": "Plan\nIt works in main.go, really.",
		"See [the docs](https://example.com/a?b=c).":     "See the docs.",
		"See https://www.example.com/a/b?c=d now":        "See example.com now",
		"Run:\n\n```sh\nrm -rf /\n```\n\nDone.":          "Run:\nDone.",
		"- one\n- two\n\n1. three":                       "one\ntwo\nthree",
		"| A | B |\n|---|---|\n| 1 | 2 |":                "A\nB\n1\n2",
		"a line\nand another":                            "a line\nand another",
		`2 \* 3 <b>x</b>`:                                "2 * 3 x",
		"```\nonly code\n```":                            "",
	} {
		if got := Plain(in); got != want {
			t.Errorf("Plain(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSentences(t *testing.T) {
	got := sentences("Dr. Kim paid 3.14 for v2.0. Did J. Smith? 네. 今天很好。明天见！\n---\n1. First")
	want := []string{"Dr. Kim paid 3.14 for v2.0.", "Did J. Smith?", "네.", "今天很好。", "明天见！", "1. First"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}

func TestLanguage(t *testing.T) {
	for _, c := range []struct{ text, mine, want string }{
		{"The answer is on the page.", "", "en"},
		{"안녕하세요, Alex.", "en", "ko"},
		{"Das ist nicht der Plan.", "", "de"},
		{"No está en la lista de los que son.", "", "es"},
		{"Das ist nicht der Plan.", "ko", "de"},
		{"OK", "fr", "fr"},
		{"OK", "ko", "en"}, // Korean isn't written like that
		{"Привет, как дела?", "", "ru"},
		{"Їжак і кіт", "", "uk"},
		{"今天天气很好", "", "zh"},
		{"今日はいい天気", "", "en"}, // no Japanese voice
		{"नमस्ते", "", "hi"},
	} {
		if got := Language(c.text, all, c.mine); got != c.want {
			t.Errorf("Language(%q, mine %q) = %s, want %s", c.text, c.mine, got, c.want)
		}
	}
	if got := Language("Das ist nicht der Plan.", []string{"en", "ko"}, "de"); got != "en" {
		t.Errorf("a language without a voice: %s", got)
	}
}

func TestParts(t *testing.T) {
	long := strings.Repeat("This is a sentence that is about fifty letters. ", 30)
	ps := Parts(long, all, "")
	if len(ps) < 3 || utf8.RuneCountInString(ps[0].Text) > firstPart {
		t.Fatalf("%d parts, the first of %d", len(ps), len(ps[0].Text))
	}
	var joined []string
	for _, p := range ps {
		if n := utf8.RuneCountInString(p.Text); n > laterPart || p.Language != "en" || !strings.HasSuffix(p.Text, ".") {
			t.Errorf("part of %d in %s: %q", n, p.Language, p.Text)
		}
		joined = append(joined, p.Text)
	}
	if strings.Join(joined, " ") != strings.TrimSpace(long) {
		t.Error("the parts are not the message")
	}
	got := Parts("Here is the text for you.\n\n안녕하세요. 반갑습니다.", all, "")
	if len(got) != 2 || got[0].Language != "en" || got[1] != (Part{"안녕하세요. 반갑습니다.", "ko"}) {
		t.Errorf("two languages: %+v", got)
	}
	// One word of 2,000 characters, in a script without spaces, stays valid.
	for _, p := range Parts(strings.Repeat("天", 2000), all, "") {
		if !utf8.ValidString(p.Text) || utf8.RuneCountInString(p.Text) > laterPart {
			t.Errorf("a bad cut: %d", len(p.Text))
		}
	}
	if ps := Parts("```\ncode\n```\n👍", all, ""); len(ps) != 0 {
		t.Errorf("nothing to say: %+v", ps)
	}
}
