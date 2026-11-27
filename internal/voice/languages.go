// Package voice holds what voice messages (0120) share between the API, the
// pages and the preferences: the languages a person can choose.
package voice

import (
	"slices"
	"strings"
)

// Language is one language a voice message can be spoken in.
type Language struct {
	Code    string // ISO 639-1, as Whisper takes it: "ko"
	Native  string // its own name: "한국어"
	English string // "Korean"
}

// Languages is the one list of languages offered in the composer and the
// voice_language preference; add a language here. The server still accepts
// any two-letter code from an API caller.
var Languages = []Language{
	{"ko", "한국어", "Korean"},
	{"en", "English", "English"},
	{"ja", "日本語", "Japanese"},
	{"zh", "中文", "Chinese"},
	{"es", "Español", "Spanish"},
	{"fr", "Français", "French"},
	{"de", "Deutsch", "German"},
	{"pt", "Português", "Portuguese"},
	{"it", "Italiano", "Italian"},
	{"vi", "Tiếng Việt", "Vietnamese"},
	{"hi", "हिन्दी", "Hindi"},
	{"ar", "العربية", "Arabic"},
	{"ru", "Русский", "Russian"},
}

// Name returns a code's native and English names. A code not in Languages
// is shown upper-case for both ("TH"); an empty code gives empty names.
func Name(code string) (native, english string) {
	for _, l := range Languages {
		if l.Code == code {
			return l.Native, l.English
		}
	}
	up := strings.ToUpper(code)
	return up, up
}

// ByEnglish is Languages sorted by English name, as the "All languages"
// list shows them.
func ByEnglish() []Language {
	ls := slices.Clone(Languages)
	slices.SortFunc(ls, func(a, b Language) int { return strings.Compare(a.English, b.English) })
	return ls
}
