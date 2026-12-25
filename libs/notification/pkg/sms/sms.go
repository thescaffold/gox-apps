// Package sms measures and prepares the text of an SMS: which alphabet it needs, how many parts it
// is sent (and billed) as, and how to write it in the GSM-7 alphabet so it stays short.
package sms

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Encoding is the alphabet a text is sent in.
type Encoding string

const (
	// GSM7 is the GSM 03.38 alphabet: 160 characters in one part, 153 in each of several.
	GSM7 Encoding = "gsm7"
	// UCS2 is used for the whole text as soon as one character is outside GSM-7: 70 characters in
	// one part, 67 in each of several.
	UCS2 Encoding = "ucs2"
)

const (
	basic = "@£$¥èéùìòÇ\nØø\rÅåΔ_ΦΓΛΩΠΨΣΘΞÆæßÉ !\"#¤%&'()*+,-./0123456789:;<=>?" +
		"¡ABCDEFGHIJKLMNOPQRSTUVWXYZÄÖÑÜ§¿abcdefghijklmnopqrstuvwxyzäöñüà"
	// extended characters take two places: an escape and the character.
	extended = "\f^{}\\[~]|€"
)

// width is how many of the 160 places r takes; 0 when it is not in the alphabet.
var width = func() map[rune]int {
	m := map[rune]int{}
	for _, r := range basic {
		m[r] = 1
	}
	for _, r := range extended {
		m[r] = 2
	}
	return m
}()

// Size is what a text costs to send.
type Size struct {
	Encoding Encoding `json:"encoding"`
	// Units are the places used: septets in GSM-7, UTF-16 units in UCS-2.
	Units int `json:"units"`
	// Segments are the parts it is sent as, which is what providers bill.
	Segments int `json:"segments"`
}

// Measure counts text as the networks do. An extended GSM-7 character, or a character outside the
// basic plane in UCS-2, takes two places and is never split between two parts.
func Measure(text string) Size {
	s := Size{Encoding: GSM7}
	for _, r := range text {
		if width[r] == 0 {
			s.Encoding = UCS2
			break
		}
	}
	single, multi := 160, 153
	if s.Encoding == UCS2 {
		single, multi = 70, 67
	}
	parts, used := 0, multi
	for _, r := range text {
		w := Width(r, s.Encoding)
		s.Units += w
		if used+w > multi {
			parts, used = parts+1, 0
		}
		used += w
	}
	if s.Segments = parts; s.Units > 0 && s.Units <= single {
		s.Segments = 1
	}
	return s
}

// Width is the places r takes in enc; 0 when GSM-7 does not have it.
func Width(r rune, enc Encoding) int {
	if enc == GSM7 {
		return width[r]
	}
	if r > 0xFFFF {
		return 2
	}
	return 1
}

// plain are characters written differently in GSM-7 that decomposing does not reach.
var plain = map[rune]string{
	'“': `"`, '”': `"`, '„': `"`, '«': `"`, '»': `"`, '‘': "'", '’': "'", '‚': "'", 'ʼ': "'", '`': "'", '´': "'",
	'–': "-", '—': "-", '−': "-", '‐': "-", '‑': "-", '•': "-", '·': "-", '…': "...", '×': "x", '\t': " ",
	'⁄': "/", '≥': ">=", '≤': "<=", '≠': "!=", '≈': "~",
	'₦': "NGN ", '₵': "GHS ", '₹': "INR ",
	'ł': "l", 'Ł': "L", 'đ': "d", 'Đ': "D", 'ı': "i", 'œ': "oe", 'Œ': "OE", 'ð': "d", 'Ð': "D", 'þ': "th", 'Þ': "Th",
	'ɓ': "b", 'Ɓ': "B", 'ɗ': "d", 'Ɗ': "D", 'ƙ': "k", 'Ƙ': "K", 'ƴ': "y", 'Ƴ': "Y", 'ŋ': "n", 'Ŋ': "N",
	'ə': "e", 'Ə': "E", 'ǝ': "e", 'Ǝ': "E", 'ɛ': "e", 'Ɛ': "E", 'ɔ': "o", 'Ɔ': "O",
}

// Joiners shape the letters around them in Indic and Arabic scripts.
const zwnj, zwj = '\u200c', '\u200d'

// Fold writes text in GSM-7 where a reader loses little by it: marks GSM-7 lacks come off letters
// ("Ọláolúwa" is "Olaoluwa"), typographic quotes and dashes become plain ones, and symbols with no
// plain form (emoji) are left out. Letters of another script stay as they are, with the marks,
// vowel signs and joiners that belong to them, so the text is then sent in UCS-2: Measure says so.
func Fold(text string) string {
	var b strings.Builder
	kept := false // the last letter stayed in its own script, and so do the marks on it
	for _, r := range norm.NFC.String(text) {
		if kept && (unicode.In(r, unicode.Mn, unicode.Me) || r == zwnj || r == zwj) {
			b.WriteRune(r)
			continue
		}
		kept = false
		if width[r] > 0 {
			b.WriteRune(r)
			continue
		}
		if p, ok := plain[r]; ok {
			b.WriteString(p)
			continue
		}
		if unicode.IsSpace(r) {
			b.WriteByte(' ')
			continue
		}
		if unicode.In(r, unicode.So, unicode.Sk, unicode.Sm, unicode.C, unicode.Mn, unicode.Me) {
			continue
		}
		var letters strings.Builder
		folds := true
		for _, d := range norm.NFKD.String(string(r)) {
			if unicode.Is(unicode.Mn, d) {
				continue
			}
			if p, ok := plain[d]; ok {
				letters.WriteString(p)
				continue
			}
			folds = folds && width[d] > 0
			letters.WriteRune(d)
		}
		if folds {
			b.WriteString(letters.String())
		} else {
			b.WriteRune(r)
			kept = true
		}
	}
	return b.String()
}
