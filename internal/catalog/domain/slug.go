package domain

import (
	"bytes"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// maxSlugWords caps the title part of a slug, cut at a word.
const maxSlugWords = 60

var listingCode = regexp.MustCompile(`^[0-9a-hjkmnp-tv-z]{8}$`)

// bases holds, for each rune below len(bases), the one rune Slug keeps of
// it once lowercased and stripped of accents, or -1 for an accent alone.
// 0 marks a rune that takes the slow path through norm.NFD.
var bases = func() (t [0x1F00]rune) {
	for r := range rune(len(t)) {
		var kept []rune
		for _, d := range norm.NFD.String(string(unicode.ToLower(r))) {
			if !unicode.Is(unicode.Mn, d) {
				kept = append(kept, d)
			}
		}
		switch {
		case len(kept) == 0:
			t[r] = -1
		case len(kept) == 1 && kept[0] != 0:
			t[r] = kept[0]
		default:
		}
	}
	return t
}()

// Slug is a listing's web address name: the title without accents, in
// lowercase words joined by hyphens, then the code. Only the code finds
// the listing, so an edited title keeps old addresses working. Cards call
// it for every listing they show, so the common runes skip norm.NFD.
func Slug(title, code string) string {
	if code == "" {
		return ""
	}
	b := make([]byte, 0, min(len(title), maxSlugWords+1)+1+len(code))
	gap := false
	keep := func(r rune) {
		if r == 'đ' {
			r = 'd'
		}
		if r > unicode.MaxASCII || (!unicode.IsLetter(r) && !unicode.IsDigit(r)) {
			gap = len(b) > 0
			return
		}
		if gap {
			b = append(b, '-')
			gap = false
		}
		b = append(b, byte(r))
	}
	for _, r := range title {
		switch {
		case r >= 'A' && r <= 'Z':
			keep(r + 'a' - 'A')
		case r <= unicode.MaxASCII:
			keep(r)
		case r < rune(len(bases)) && bases[r] == -1:
		case r < rune(len(bases)) && bases[r] != 0:
			keep(bases[r])
		default:
			for _, d := range norm.NFD.String(string(unicode.ToLower(r))) {
				if !unicode.Is(unicode.Mn, d) {
					keep(d)
				}
			}
		}
	}
	if len(b) > maxSlugWords {
		b = b[:maxSlugWords]
		if i := bytes.LastIndexByte(b, '-'); i > 0 {
			b = b[:i]
		}
	}
	if len(b) == 0 {
		return code
	}
	return string(append(append(b, '-'), code...))
}

// CodeOf is the listing code a slug ends with, or "" when it ends with
// none.
func CodeOf(slug string) string {
	code := strings.ToLower(slug[strings.LastIndexByte(slug, '-')+1:])
	if !listingCode.MatchString(code) {
		return ""
	}
	return code
}
