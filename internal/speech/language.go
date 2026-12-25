package speech

import (
	"slices"
	"strings"
	"unicode"
)

// Languages in Latin letters, by short words common in them. A word that
// several share counts for each.
var common = func() map[string]map[string]bool {
	m := map[string]map[string]bool{}
	for lang, words := range map[string]string{
		"en": "the and is of to in that it was for with this are you not have all there be on we can your",
		"fr": "le la les et est des une dans que pour pas sur avec vous ce il ne sont du au je nous",
		"de": "der die das und ist nicht ein eine mit für auf den im es sind zu von alle ich sie wir",
		"es": "el la los las y es de que en una un por con para no se son está todas todos lo",
		"it": "il lo la gli e è di che in una un per con non sono del della tutti tutte ho",
		"pt": "o a os as e é de que em uma um por com para não são do da todos todas foi",
		"cs": "a je v na se že to s z do pro jsou není byl jsem všechny ale jako který",
	} {
		m[lang] = map[string]bool{}
		for _, w := range strings.Fields(words) {
			m[lang][w] = true
		}
	}
	return m
}()

// Language is the language to read s in: one of known, or else English. The
// letters decide where they can. Among languages in Latin letters common
// words do, and the reader's own, mine, wins a tie.
func Language(s string, known []string, mine string) string {
	if l := guess(s, known, mine); slices.Contains(known, l) {
		return l
	}
	return "en"
}

func guess(s string, known []string, mine string) string {
	var latin, cyrillic, arabic, devanagari, han, kana int
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Hangul, r):
			return "ko" // also among other letters
		case unicode.Is(unicode.Latin, r):
			latin++
		case unicode.Is(unicode.Cyrillic, r):
			cyrillic++
		case unicode.Is(unicode.Arabic, r):
			arabic++
		case unicode.Is(unicode.Devanagari, r):
			devanagari++
		case unicode.Is(unicode.Han, r):
			han++
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			kana++
		}
	}
	switch {
	case cyrillic > latin:
		if strings.ContainsAny(strings.ToLower(s), "іїєґ") {
			return "uk"
		}
		return "ru"
	case arabic > latin:
		if strings.ContainsAny(s, "پچژگیک") {
			return "fa"
		}
		return "ar"
	case devanagari > latin:
		return "hi"
	case (han+kana)*3 > latin: // a character says more than a letter
		if kana > 0 {
			return "ja"
		}
		return "zh"
	}
	best, most := "en", 0
	if common[mine] != nil && slices.Contains(known, mine) {
		best = mine
	}
	words := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) })
	points := func(l string) (n int) {
		for _, w := range words {
			if common[l][w] {
				n++
			}
		}
		return n
	}
	most = points(best)
	for _, l := range known {
		if n := points(l); n > most {
			best, most = l, n
		}
	}
	return best
}
