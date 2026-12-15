package domain_test

import (
	"strings"
	"testing"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/shopnexus/server/internal/catalog/domain"
)

func TestSlug(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, title, code, want string }{
		{"accents and đ", "Xe đạp Giant Escape 3", "k7m2qx9a", "xe-dap-giant-escape-3-k7m2qx9a"},
		{"punctuation is one hyphen", "iPhone 13 – 256GB (còn BH)!", "k7m2qx9a", "iphone-13-256gb-con-bh-k7m2qx9a"},
		{"no words", "🔥🔥", "k7m2qx9a", "k7m2qx9a"},
		{
			"cut at a word", "Bàn làm việc gỗ sồi tự nhiên chân sắt sơn tĩnh điện kích thước một mét hai", "k7m2qx9a",
			"ban-lam-viec-go-soi-tu-nhien-chan-sat-son-tinh-dien-kich-k7m2qx9a",
		},
		{"no code", "Xe đạp", "", ""},
	} {
		if got := domain.Slug(c.title, c.code); got != c.want {
			t.Errorf("%s: Slug(%q) = %q, want %q", c.name, c.title, got, c.want)
		}
	}
}

func TestCodeOf(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ slug, want string }{
		{"xe-dap-giant-escape-3-k7m2qx9a", "k7m2qx9a"},
		{"k7m2qx9a", "k7m2qx9a"},
		{"xe-dap-K7M2QX9A", "k7m2qx9a"},
		{"xe-dap", ""},
		{"xe-dap-k7m2qx9i", ""}, // i is not in the alphabet
		{"0193a1b2-4248-73ad-8361-58d52805d45b", ""},
		{"", ""},
	} {
		if got := domain.CodeOf(c.slug); got != c.want {
			t.Errorf("CodeOf(%q) = %q, want %q", c.slug, got, c.want)
		}
	}
}

// slugByNFD is Slug as first written, normalizing the whole title: the
// reference the fast path must match.
func slugByNFD(title, code string) string {
	var b strings.Builder
	gap := false
	for _, r := range norm.NFD.String(strings.ToLower(title)) {
		switch {
		case r == 'đ':
			r = 'd'
		case unicode.Is(unicode.Mn, r):
			continue
		default:
		}
		if r > unicode.MaxASCII || (!unicode.IsLetter(r) && !unicode.IsDigit(r)) {
			gap = b.Len() > 0
			continue
		}
		if gap {
			b.WriteByte('-')
			gap = false
		}
		b.WriteRune(r)
	}
	words := b.String()
	if len(words) > 60 {
		words = words[:60]
		if i := strings.LastIndexByte(words, '-'); i > 0 {
			words = words[:i]
		}
	}
	if words == "" {
		return code
	}
	return words + "-" + code
}

func TestSlugMatchesNFD(t *testing.T) {
	t.Parallel()
	titles := make([]string, 0, 0x3200)
	titles = append(titles,
		"Xe đạp Giant Escape 3", "ĐIỆN THOẠI Samsung Galaxy S24 Ultra – Đen", "Bàn ghế gỗ́ é ậ",
		"Ⅻ ﬁ Å ǅ İ ẞ ß Ω K ⓐ ①", "\xff\xfebad utf8", "한국어 日本語 Ελληνικά Русский", "  --  ",
	)
	for r := range rune(0x3100) {
		titles = append(titles, "xe "+string(r)+"dap"+string(r))
	}
	for _, r := range []rune{0xAC00, 0xD7A3, 0xFB01, 0xFF21, 0x1D400, 0x1F525} {
		titles = append(titles, "a"+string(r)+"b")
	}
	for _, title := range titles {
		if got, want := domain.Slug(title, "k7m2qx9a"), slugByNFD(title, "k7m2qx9a"); got != want {
			t.Errorf("Slug(%q) = %q, want %q", title, got, want)
		}
	}
}

func BenchmarkSlug(b *testing.B) {
	for b.Loop() {
		domain.Slug("Xe đạp thể thao Giant Escape 3 size M màu xanh, còn mới 95%", "k7m2qx9a")
	}
}

func BenchmarkSlugByNFD(b *testing.B) {
	for b.Loop() {
		slugByNFD("Xe đạp thể thao Giant Escape 3 size M màu xanh, còn mới 95%", "k7m2qx9a")
	}
}
