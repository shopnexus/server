package reader

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/discovery/domain"
	"github.com/shopnexus/server/internal/platform/textkey"

	"golang.org/x/text/unicode/norm"
)

const (
	number = `(\d{1,3}(?:[.,]\d{3})+|\d+(?:[.,]\d+)?)`
	unit   = `(triệu|trieu|tr|củ|cu|million|mil|m|k|nghìn|nghin|ngàn|ngan|đồng|dong|đ|d|vnd)`
	over   = `(?:trên|tren|từ|tu|hơn|hon|over|above|from|min|>=?)`
	under  = `(?:dưới|duoi|không quá|khong qua|tối đa|toi da|under|below|less than|max|<=?)`
	about  = `(?:khoảng|khoang|tầm|tam|cỡ|co|around|about|~)`
	// before and after are a word's edges: RE2 has no lookaround and its \b
	// knows ASCII alone.
	before = `(?i)(?:^|[^\pL\pN_])`
	after  = `(?:$|[^\pL\pN_])`
	// beforeNumber keeps "1.5" from being read as "5".
	beforeNumber = `(?i)(?:^|[^\pL\pN_.,])`
)

// whole matches a phrase as whole words; its group 1 is the phrase.
func whole(phrase string) *regexp.Regexp {
	return regexp.MustCompile(before + `(` + phrase + `)` + after)
}

var (
	priceRange = regexp.MustCompile(beforeNumber + `((?:(?:giá|gia|từ|tu|from|between|tầm|tam|khoảng|khoang)\s*)*` +
		number + `\s*` + unit + `?\s*(?:-|–|đến|den|tới|toi|to|and)\s*` + number + `\s*` + unit + `)` + after)
	priceOne = regexp.MustCompile(beforeNumber + `((?:giá\s*|gia\s*|price\s*)?(?:(` + over + `)|(` + under + `)|(` + about + `))\s*` +
		number + `\s*` + unit + `(\d)?(?:\s*vnd)?)` + after)
	priceBare = regexp.MustCompile(beforeNumber + `(` + number + `\s*(triệu|trieu|tr|củ)(\d)?)` + after)
	// plainAmount is an amount in full đồng, whose unit people leave out.
	plainAmount = regexp.MustCompile(beforeNumber + `(([1-9]\d{0,2}(?:[.,]\d{3}){1,3}|[1-9]\d{5,9})(?:\s*(?:vnđ|vnd|đồng|dong|đ|d))?)` + after)
	grouped     = regexp.MustCompile(`^\d{1,3}(?:[.,]\d{3})+$`)

	nearMe = whole(`(?:gần|gan)\s+(?:(?:chỗ|cho|nhà|nha)\s+)?(?:tôi|toi|mình|minh|đây|day|nhà|nha)|near\s?(?:me|by)|quanh đây|(?:\d+\s*km\s*)?xung quanh`)
	fresh  = whole(`mới đăng|moi dang|vừa đăng|vua dang|recently posted|just posted`)
	offers = whole(`thương lượng|thuong luong|trả giá|tra gia|có bớt|co bot|bớt giá|negotiable`)
	filler = whole(`giá rẻ|gia re|giá|cheap|vnd`)

	conditions = []struct {
		is    catalogdomain.Condition
		words *regexp.Regexp
	}{
		{catalogdomain.ConditionLikeNew, whole(`like new|likenew|99%|98%|như mới|nhu moi|còn mới|con moi|lướt|luot`)},
		{catalogdomain.ConditionNew, whole(`mới 100%|moi 100%|hàng mới|hang moi|nguyên seal|nguyen seal|brand new|mới tinh|chưa dùng|new`)},
		{catalogdomain.ConditionUsed, whole(`cũ|đã qua sử dụng|da qua su dung|second ?hand|2nd|used|đã dùng|cu`)},
	}

	district  = whole(`district \d+`)
	shortened = regexp.MustCompile(`^(ip|ss)(\d+)$`)
)

// abbreviations are the short forms and slips people type, by the word.
//
//nolint:goconst // a table reads better with its words in place
var abbreviations = map[string]string{
	"mac": "macbook", "mb": "macbook", "ip": "iphone", "iphon": "iphone", "ipone": "iphone",
	"prm": "pro max", "promax": "pro max", "pm": "pro max",
	"đt": "điện thoại", "dt": "điện thoại", "dthoai": "điện thoại", "đthoai": "điện thoại",
	"lap": "laptop", "ss": "samsung", "samsum": "samsung", "xm": "xiaomi", "mtb": "máy tính bảng",
	"sdp": "sạc dự phòng", "tn": "tai nghe", "đh": "đồng hồ", "qa": "quần áo", "sgk": "sách giáo khoa",
	"vf": "vinfast", "huyndai": "hyundai", "hyunđai": "hyundai",
}

// place is one way to write a province, folded.
type place struct {
	key, name string
	words     *regexp.Regexp
}

// places are the provinces' names and their short forms, longest first.
var places = func() []place {
	var out []place
	add := func(key, name string) {
		out = append(out, place{key, name, whole(`(?:(?:o|tai|khu vuc|in|tp\.?)\s+)?` + regexp.QuoteMeta(key))})
	}
	for _, name := range []string{
		"Hà Nội", "Cao Bằng", "Tuyên Quang", "Điện Biên", "Lai Châu", "Sơn La", "Lào Cai", "Thái Nguyên", "Lạng Sơn", "Quảng Ninh",
		"Bắc Ninh", "Phú Thọ", "Hải Phòng", "Hưng Yên", "Ninh Bình", "Thanh Hoá", "Nghệ An", "Hà Tĩnh", "Quảng Trị", "Huế", "Đà Nẵng",
		"Quảng Ngãi", "Gia Lai", "Khánh Hoà", "Đắk Lắk", "Lâm Đồng", "Đồng Nai", "Hồ Chí Minh", "Tây Ninh", "Đồng Tháp", "Vĩnh Long",
		"An Giang", "Cần Thơ", "Cà Mau",
	} {
		add(textkey.Fold(name), name)
	}
	for _, key := range []string{"hcm", "tphcm", "tp hcm", "sai gon", "saigon", "sg", "ho chi minh city"} {
		add(key, "Hồ Chí Minh")
	}
	for _, key := range []string{"hn", "hanoi"} {
		add(key, "Hà Nội")
	}
	add("danang", "Đà Nẵng")
	slices.SortStableFunc(out, func(a, b place) int { return len(b.key) - len(a.key) })
	return out
}()

// cut takes every match of re's group 1 out of s, and reports whether there
// was any.
func cut(re *regexp.Regexp, s string) (string, bool) {
	var b strings.Builder
	pos := 0
	for pos < len(s) {
		m := re.FindStringSubmatchIndex(s[pos:])
		if m == nil {
			break
		}
		b.WriteString(s[pos:pos+m[2]] + " ")
		pos += m[3]
	}
	return b.String() + s[pos:], pos > 0
}

// rules reads the parts of q that have a fixed form. What is left is Typed.
func rules(q string) domain.Reading {
	var r domain.Reading
	s := strings.Join(strings.Fields(norm.NFC.String(q)), " ")
	s = readPrice(s, &r)
	s, r.NearMe = cut(nearMe, s)
	s, r.Fresh = cut(fresh, s)
	s, r.Offers = cut(offers, s)
	s = readPlace(s, &r)
	for _, c := range conditions {
		m := c.words.FindStringSubmatchIndex(s)
		if m == nil {
			continue
		}
		// "cu" and "new" are also parts of names ("cu sac", "new balance"),
		// so they count as the last word alone.
		word := strings.ToLower(s[m[2]:m[3]])
		if (word == "cu" || word == "new") && strings.TrimSpace(s[m[3]:]) != "" {
			continue
		}
		r.Conditions = append(r.Conditions, c.is)
		s = s[:m[2]] + " " + s[m[3]:]
	}
	s, _ = cut(filler, s)
	var words []string
	for w := range strings.FieldsSeq(s) {
		low := strings.ToLower(w)
		if m := shortened.FindStringSubmatch(low); m != nil {
			words = append(words, abbreviations[m[1]], m[2])
		} else if full, ok := abbreviations[low]; ok {
			words = append(words, full)
		} else {
			words = append(words, w)
		}
	}
	s = strings.Join(words, " ")
	if m := district.FindStringSubmatchIndex(s); m != nil {
		s = s[:m[2]] + "quận" + s[m[2]+len("district"):]
	}
	if r.Typed = s; s == "" {
		r.Typed = q
	}
	return r
}

// readPrice reads the first price in s and returns s without it.
func readPrice(s string, r *domain.Reading) string {
	if rest, found := priceIn(s, r); found {
		return rest
	}
	// "dưới 1.000.000" and "dưới 5000000" read as amounts in đồng.
	full := plainAmount.ReplaceAllStringFunc(s, func(m string) string {
		at := plainAmount.FindStringSubmatchIndex(m)
		n := strings.NewReplacer(".", "", ",", "").Replace(m[at[4]:at[5]])
		return m[:at[2]] + n + " đ" + m[at[3]:]
	})
	if rest, found := priceIn(full, r); found {
		return rest
	}
	return s
}

func priceIn(s string, r *domain.Reading) (string, bool) {
	const least = 10_000 // đồng; below it the number is a size or a count
	var at []int
	var lo, hi int64
	if m := priceRange.FindStringSubmatchIndex(s); m != nil {
		// "2 - 3 triệu": the first number takes the second's unit.
		first := group(s, m, 3)
		if first == "" {
			first = group(s, m, 5)
		}
		lo, hi = amount(group(s, m, 2), first, ""), amount(group(s, m, 4), group(s, m, 5), "")
		if lo > hi || hi < least {
			return s, false
		}
		at = m
	} else if m = priceOne.FindStringSubmatchIndex(s); m != nil {
		n := amount(group(s, m, 5), group(s, m, 6), group(s, m, 7))
		if n < least {
			return s, false
		}
		switch {
		case m[4] >= 0:
			lo = n
		case m[6] >= 0:
			hi = n
		default:
			lo, hi = around(n)
		}
		at = m
	} else if m = priceBare.FindStringSubmatchIndex(s); m != nil {
		n := amount(group(s, m, 2), group(s, m, 3), group(s, m, 4))
		if n < 10*least {
			return s, false
		}
		lo, hi = around(n)
		at = m
	} else {
		return s, false
	}
	r.PriceMin, r.PriceMax = lo, hi
	return s[:at[2]] + " " + s[at[3]:], true
}

func around(n int64) (lo, hi int64) { return n * 8 / 10, n * 12 / 10 }

func group(s string, m []int, i int) string {
	if m[2*i] < 0 {
		return ""
	}
	return s[m[2*i]:m[2*i+1]]
}

// amount is a number with its unit in đồng; tenth is the 5 of "1tr5".
func amount(n, unit, tenth string) int64 {
	if grouped.MatchString(n) {
		n = strings.NewReplacer(".", "", ",", "").Replace(n)
	}
	v, err := strconv.ParseFloat(strings.ReplaceAll(n, ",", "."), 64)
	if err != nil {
		return 0
	}
	switch textkey.Fold(unit) {
	case "trieu", "tr", "cu", "million", "mil", "m":
		v *= 1e6
		if tenth != "" {
			v += float64(tenth[0]-'0') * 1e5
		}
	case "k", "nghin", "ngan":
		v *= 1e3
	default:
	}
	if v > 1e15 {
		return 0
	}
	return int64(v + 0.5)
}

// readPlace reads a province that follows other words and returns s without
// it.
func readPlace(s string, r *domain.Reading) string {
	letters := []rune(s)
	folded := make([]rune, len(letters))
	for i, l := range letters {
		folded[i] = foldLetter(l)
	}
	f := string(folded)
	for _, p := range places {
		if !strings.Contains(f, p.key) {
			continue
		}
		m := p.words.FindStringSubmatchIndex(f)
		if m == nil {
			continue
		}
		from, to := len([]rune(f[:m[2]])), len([]rune(f[:m[3]]))
		if strings.TrimSpace(string(letters[:from])) == "" {
			continue
		}
		r.Place = p.name
		return string(letters[:from]) + " " + string(letters[to:])
	}
	return s
}

// foldLetter is textkey.Fold for one letter, so indices stay the same.
func foldLetter(l rune) rune {
	if l < 0x80 {
		return unicode.ToLower(l)
	}
	if f := []rune(textkey.Fold(string(l))); len(f) == 1 {
		return f[0]
	}
	return l
}
