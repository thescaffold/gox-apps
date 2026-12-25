package sms

import (
	"strings"
	"testing"
)

func TestMeasure(t *testing.T) {
	for _, c := range []struct {
		name string
		text string
		want Size
	}{
		{"empty", "", Size{GSM7, 0, 0}},
		{"one part", strings.Repeat("a", 160), Size{GSM7, 160, 1}},
		{"one over", strings.Repeat("a", 161), Size{GSM7, 161, 2}},
		{"two full parts", strings.Repeat("a", 306), Size{GSM7, 306, 2}},
		{"a third", strings.Repeat("a", 307), Size{GSM7, 307, 3}},
		{"accents GSM-7 has", strings.Repeat("é", 160), Size{GSM7, 160, 1}},
		{"extended take two", strings.Repeat("€", 80), Size{GSM7, 160, 1}},
		{"one extended too many", strings.Repeat("€", 81), Size{GSM7, 162, 2}},
		// 152 + a two-place character does not fit in 153, so the character starts the next part.
		{"an escape is not split", strings.Repeat("a", 152) + "€" + strings.Repeat("a", 152), Size{GSM7, 306, 3}},
		{"one letter outside GSM-7", "ọ" + strings.Repeat("a", 69), Size{UCS2, 70, 1}},
		{"UCS-2 over one part", "ọ" + strings.Repeat("a", 70), Size{UCS2, 71, 2}},
		{"UCS-2 two full parts", strings.Repeat("ọ", 134), Size{UCS2, 134, 2}},
		{"UCS-2 three", strings.Repeat("ọ", 135), Size{UCS2, 135, 3}},
		{"an emoji takes two", strings.Repeat("😀", 35), Size{UCS2, 70, 1}},
		// 66 + a pair does not fit in 67.
		{"a pair is not split", strings.Repeat("ọ", 66) + "😀" + strings.Repeat("ọ", 66), Size{UCS2, 134, 3}},
	} {
		if got := Measure(c.text); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestFold(t *testing.T) {
	for in, want := range map[string]string{
		"Ọláolúwa Adébáyọ̀":   "Olaoluwa Adébayo",
		"Chiọma Nwáńkwọ":      "Chioma Nwankwo",
		"Ɗanladi Ƙwankwaso":   "Danladi Kwankwaso",
		"Zoë Müller, São":     "Zoe Müller, Sao",
		"“Fees” – paid…":      `"Fees" - paid...`,
		"₦5,000 due":          "NGN 5,000 due",
		"Well done 🎉👏🏽!":      "Well done !",
		"no\u00a0break\ttab":  "no break tab",
		"a\u200bb\u0000c":     "abc",
		"Ọ\u0301la":           "Ola",
		"ﬁne ½":               "fine 1/2",
		"plain {text} [ok] €": "plain {text} [ok] €",
	} {
		got := Fold(in)
		if got != want {
			t.Errorf("Fold(%q) = %q, want %q", in, got, want)
		}
		if m := Measure(got); m.Encoding != GSM7 {
			t.Errorf("%q is still %s", got, m.Encoding)
		}
	}
	// Another script is kept, not guessed at, and so are the marks its letters need.
	for in, want := range map[string]string{
		"Aisha عائشة":      "Aisha عائشة",
		"مُحَمَّد":         "مُحَمَّد",
		"कुमार":            "कुमार",
		"क्\u200dष":        "क्\u200dष",
		"می\u200cخواهم":    "می\u200cخواهم",
		"ผู้ใหญ่":          "ผู้ใหญ่",
		"தமிழ்":            "தமிழ்",
		"አማርኛ":             "አማርኛ",
		"कुमार Ṣọlá":       "कुमार Sola",
		"कु 🎉\ufe0f\u200d": "कु ",
	} {
		if got := Fold(in); got != want || Measure(got).Encoding != UCS2 {
			t.Errorf("another script: Fold(%q) = %q, want %q", in, got, want)
		}
	}
}
