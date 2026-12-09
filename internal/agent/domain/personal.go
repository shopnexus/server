package domain

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// PersonalKind is a kind of customers' personal data the guard hides from
// the console agent.
type PersonalKind string

const (
	PersonalPhone   PersonalKind = "phone"
	PersonalEmail   PersonalKind = "email"
	PersonalBank    PersonalKind = "bank_account"
	PersonalIDCard  PersonalKind = "id_card"
	PersonalAddress PersonalKind = "address"
)

// PersonalKinds are the kinds, in the order the settings list them.
var PersonalKinds = []PersonalKind{PersonalPhone, PersonalEmail, PersonalBank, PersonalIDCard, PersonalAddress}

// Prefix is the start of the names a kind's values take: PHONE_1, PHONE_2.
func (k PersonalKind) Prefix() string { return strings.ToUpper(string(k)) }

var guardName = regexp.MustCompile(`^(PHONE|EMAIL|BANK_ACCOUNT|ID_CARD|ADDRESS)_([1-9][0-9]{0,8})$`)

// GuardName says whether name is one the guard gives a value, which a
// member's secret may not take.
func GuardName(name string) bool { return guardName.MatchString(name) }

// KindOfName is the kind of a value the guard named name.
func KindOfName(name string) (PersonalKind, bool) {
	m := guardName.FindStringSubmatch(name)
	if m == nil {
		return "", false
	}
	return PersonalKind(strings.ToLower(m[1])), true
}

// GuardMark is how the agent reads a hidden value: the agent runtime's
// mark of a secret.
func GuardMark(name string) string { return "[hidden: " + name + "]" }

// Personal is a personal value found at text[Start:End], with Value in
// the form the guard keeps: a phone as +84..., an email in lower case,
// digits only for an account or ID number.
type Personal struct {
	Kind       PersonalKind
	Value      string
	Start, End int
}

// FindPersonal finds phones, emails, bank account and ID numbers and
// streets in text, in order. Precision first: a JSON key or nearby words
// decide; IDs, codes, amounts, dates and URLs are left alone.
func FindPersonal(text string) []Personal {
	f := finder{text: text}
	f.skip = skipped(text)
	f.keyed()
	f.matches(emailPattern, PersonalEmail, func(s string) (string, bool) { return strings.ToLower(s), true })
	f.numbers()
	f.addresses()
	slices.SortFunc(f.found, func(a, b Personal) int { return a.Start - b.Start })
	return f.found
}

// FindPersonalJSON is FindPersonal for a JSON text: it reads only string
// values, by their key or else each on its own, and never a number or a
// key. A text that is not JSON is read as FindPersonal reads it.
func FindPersonalJSON(text string) []Personal {
	if !json.Valid([]byte(text)) {
		return FindPersonal(text)
	}
	f := finder{text: text}
	type frame struct {
		object, wantKey bool
		key             string // the key of the value read, an array's the key it is under
	}
	stack := []frame{{}}
	for i := 0; i < len(text); i++ {
		top := &stack[len(stack)-1]
		switch text[i] {
		case '{':
			stack = append(stack, frame{object: true, wantKey: true, key: top.key})
		case '[':
			stack = append(stack, frame{key: top.key})
		case '}', ']':
			stack = stack[:len(stack)-1]
		case ',':
			top.wantKey = top.object
		case '"':
			end := stringEnd(text, i)
			raw := span{i + 1, end}
			if top.object && top.wantKey {
				k, _ := unquote(text[raw.start:raw.end])
				top.key, top.wantKey = keyOf(k), false
			} else if !f.keyedValue(top.key, raw) {
				for _, p := range FindPersonal(text[raw.start:raw.end]) {
					p.Start, p.End = p.Start+raw.start, p.End+raw.start
					f.found = append(f.found, p)
				}
			}
			i = end
		default:
		}
	}
	slices.SortFunc(f.found, func(a, b Personal) int { return a.Start - b.Start })
	return f.found
}

// stringEnd is the index of the quote that closes the JSON string opened
// at start.
func stringEnd(text string, start int) int {
	for i := start + 1; i < len(text); i++ {
		switch text[i] {
		case '\\':
			i++
		case '"':
			return i
		default:
		}
	}
	return len(text)
}

// KeptForm is a value of a kind given on its own, such as an account's
// phone, in the form Personal.Value keeps; false when it is none.
func KeptForm(kind PersonalKind, value string) (string, bool) {
	switch kind {
	case PersonalPhone:
		return phoneValue(value, true)
	case PersonalEmail:
		v := strings.ToLower(strings.TrimSpace(value))
		return v, strings.Contains(v, "@")
	case PersonalAddress:
		v := collapse(value)
		return v, v != ""
	case PersonalBank, PersonalIDCard:
		return "", false // no account keeps one
	default:
		return "", false
	}
}

// DigestForm is the form a value's digest is taken of, so one value
// written two ways is found again: NFC, and for an address lower case
// without a leading "số" and with its spaces collapsed.
func DigestForm(kind PersonalKind, value string) string {
	v := norm.NFC.String(value)
	if kind != PersonalAddress {
		return v
	}
	v = collapse(strings.ToLower(v))
	for _, p := range []string{"số ", "so "} {
		v = strings.TrimPrefix(v, p)
	}
	return v
}

type span struct{ start, end int }

type finder struct {
	text  string
	skip  []span // URLs, UUIDs, dates, times, amounts and codes, which hold no personal number
	taken []span
	found []Personal
}

func overlaps(list []span, s span) bool {
	for _, x := range list {
		if s.start < x.end && x.start < s.end {
			return true
		}
	}
	return false
}

func (f *finder) add(kind PersonalKind, value string, s span) {
	f.taken = append(f.taken, s)
	f.found = append(f.found, Personal{Kind: kind, Value: value, Start: s.start, End: s.end})
}

func (f *finder) free(s span) bool { return !overlaps(f.taken, s) && !overlaps(f.skip, s) }

var (
	urlPattern  = regexp.MustCompile(`(?i)\b(?:https?://|www\.)[^\s"'<>]+`)
	uuidPattern = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	datePattern = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|[+-]\d{2}:?\d{2})?)?|\b\d{1,2}[/.-]\d{1,2}[/.-]\d{2,4}\b|\b\d{1,2}:\d{2}(?::\d{2})?\b`)
	// An amount groups its thousands (1.500.000 ₫); a code is letters, a
	// dash and digits (SN-7, T-104).
	amountPattern = regexp.MustCompile(`\b[1-9]\d{0,2}(?:[.,]\d{3})+(?:[.,]\d+)?\b`)
	codePattern   = regexp.MustCompile(`\b[A-Za-z]{1,8}[-_#]\d[\w-]*`)
	emailPattern  = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9\-]+(?:\.[A-Za-z0-9\-]+)*\.[A-Za-z]{2,24}\b`)
	// keyPattern is a JSON key and its string value.
	keyPattern = regexp.MustCompile(`"([A-Za-z_][A-Za-z0-9_\-]*)"\s*:\s*"((?:[^"\\]|\\.)*)"`)
)

func skipped(text string) []span {
	var out []span
	for _, re := range []*regexp.Regexp{urlPattern, uuidPattern, datePattern, amountPattern, codePattern} {
		for _, m := range re.FindAllStringIndex(text, -1) {
			// An amount starts a number: 123.456 in 0868.123.456 is not one.
			if re == amountPattern && m[0] > 0 && strings.ContainsRune("0123456789.,", rune(text[m[0]-1])) {
				continue
			}
			out = append(out, span{m[0], m[1]})
		}
	}
	return out
}

func (f *finder) matches(re *regexp.Regexp, kind PersonalKind, value func(string) (string, bool)) {
	for _, m := range re.FindAllStringIndex(f.text, -1) {
		s := span{m[0], m[1]}
		if !f.free(s) || jsonKeyAt(f.text, s.end) {
			continue
		}
		if v, ok := value(f.text[s.start:s.end]); ok {
			f.add(kind, v, s)
		}
	}
}

// jsonKeyAt says whether the text at end closes a JSON key: `"…": `.
func jsonKeyAt(text string, end int) bool {
	rest := text[end:]
	if !strings.HasPrefix(rest, `"`) {
		return false
	}
	return strings.HasPrefix(strings.TrimLeft(rest[1:], " \t"), ":")
}

// keyOf is a JSON key in lower case, without _ and -: phone_number is
// phonenumber.
func keyOf(k string) string {
	return strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(k))
}

func phoneKey(k string) bool {
	return strings.Contains(k, "phone") || strings.Contains(k, "mobile") ||
		slices.Contains([]string{"tel", "sdt", "sodienthoai", "dienthoai", "hotline"}, k)
}

func addressKey(k string) bool {
	if !strings.Contains(k, "address") && !strings.Contains(k, "street") && !strings.Contains(k, "diachi") && k != "line1" {
		return false
	}
	for _, not := range []string{"ip", "email", "mac", "url", "wallet", "code", "kind", "type"} {
		if strings.Contains(k, not) {
			return false
		}
	}
	return !strings.HasSuffix(k, "id")
}

// codeKey names a value that refers to a record or a resource, never a
// person: order_id, sku, tracking_code.
func codeKey(k string) bool {
	for _, suffix := range []string{"id", "ids", "code", "sku", "ref", "token", "hash", "slug", "url", "uri", "path", "key"} {
		if strings.HasSuffix(k, suffix) {
			return true
		}
	}
	return strings.Contains(k, "tracking")
}

func bankKey(k string) bool {
	for _, w := range []string{"bankaccount", "accountnumber", "accountno", "sotaikhoan", "cardnumber", "iban"} {
		if strings.Contains(k, w) {
			return true
		}
	}
	return k == "stk"
}

func idKey(k string) bool {
	for _, w := range []string{"idnumber", "idcard", "cccd", "cmnd", "nationalid", "citizenid", "identitynumber", "identitycard"} {
		if strings.Contains(k, w) {
			return true
		}
	}
	return false
}

// keyed finds the values whose JSON key says what they are, whatever
// they look like: "phone": "+84912345678", "street": "12 Nguyễn Trãi".
func (f *finder) keyed() {
	for _, m := range keyPattern.FindAllStringSubmatchIndex(f.text, -1) {
		raw := span{m[4], m[5]}
		if raw.start == raw.end || overlaps(f.taken, raw) {
			continue
		}
		f.keyedValue(keyOf(f.text[m[2]:m[3]]), raw)
	}
}

// keyedValue reads the JSON string text[raw] by its key, and says whether
// the key decided it: a personal key, or one of a record's id or code.
func (f *finder) keyedValue(key string, raw span) bool {
	val, ok := unquote(f.text[raw.start:raw.end])
	if !ok || raw.start == raw.end {
		return ok
	}
	switch {
	case phoneKey(key):
		p, isPhone := phoneValue(val, true)
		if !isPhone {
			return false // read as text: it may hold more than one
		}
		f.add(PersonalPhone, p, raw)
	case bankKey(key):
		if d, isBank := digitsOnly(val, 8, 19); isBank {
			f.add(PersonalBank, d, raw)
		} else {
			f.skip = append(f.skip, raw)
		}
	case idKey(key):
		if d, isID := digitsOnly(val, 9, 12); isID && (len(d) == 9 || len(d) == 12) {
			f.add(PersonalIDCard, d, raw)
		} else {
			f.skip = append(f.skip, raw)
		}
	case addressKey(key):
		// The street is the part before the first comma; the ward,
		// district and province after it stay, for shipping work.
		part := raw
		if i := strings.IndexByte(f.text[raw.start:raw.end], ','); i >= 0 {
			part.end = raw.start + i
		}
		for part.end > part.start && f.text[part.end-1] == ' ' {
			part.end--
		}
		street, isText := unquote(f.text[part.start:part.end])
		street = collapse(street)
		if isText && strings.ContainsAny(street, "0123456789") {
			f.add(PersonalAddress, street, part)
		}
	case codeKey(key):
		f.skip = append(f.skip, raw)
	default:
		return false
	}
	return true
}

// unquote reads the inside of a JSON string.
func unquote(raw string) (string, bool) {
	if !strings.Contains(raw, `\`) {
		return raw, true
	}
	var s string
	if err := json.Unmarshal([]byte(`"`+raw+`"`), &s); err != nil {
		return "", false
	}
	return s, true
}

func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

// digitsOnly is s's digits when s is only digits, spaces and dashes, and
// they are min to max long.
func digitsOnly(s string, minLen, maxLen int) (string, bool) {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '-':
		default:
			return "", false
		}
	}
	d := b.String()
	return d, len(d) >= minLen && len(d) <= maxLen
}

// phoneValue reads a Vietnamese mobile or landline number in any common
// form as +84...; bare84 also takes 84 without a plus, as under a phone
// key.
func phoneValue(s string, bare84 bool) (string, bool) {
	var b strings.Builder
	plus := false
	for i, r := range strings.TrimSpace(s) {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '+' && i == 0:
			plus = true
		case r == ' ' || r == '.' || r == '-' || r == '(' || r == ')':
		default:
			return "", false
		}
	}
	d := b.String()
	switch {
	case strings.HasPrefix(d, "84") && (plus || bare84) && len(d) >= 11:
		d = d[2:]
	case strings.HasPrefix(d, "0") && !plus:
		d = d[1:]
	default:
		return "", false
	}
	if !nationalPhone(d) {
		return "", false
	}
	return "+84" + d, true
}

// nationalPhone says whether d, without its 0, is a Vietnamese mobile or
// landline number.
func nationalPhone(d string) bool {
	if len(d) < 2 {
		return false
	}
	switch d[0] {
	case '3', '5', '7', '8', '9':
		if len(d) != 9 {
			return false
		}
		n, _ := strconv.Atoi(d[:2])
		switch d[0] {
		case '3':
			return n >= 32
		case '5':
			return slices.Contains([]int{52, 55, 56, 58, 59}, n)
		case '7':
			return n == 70 || n >= 76
		case '8':
			return n >= 81
		default:
			return true
		}
	case '2':
		return len(d) == 10
	default:
		return false
	}
}

// The words before a number that say it is an ID card's or a bank
// account's, in lower case.
var (
	idWords   = []string{"cccd", "cmnd", "cmt", "căn cước", "can cuoc", "chứng minh", "chung minh", "định danh", "dinh danh", "id card", "national id", "citizen id", "identity"}
	bankWords = []string{
		"stk", "số tài khoản", "so tai khoan", "tài khoản", "tai khoan", "account number", "account no", "bank account", "số thẻ", "card number",
		"ngân hàng", "ngan hang", "vietcombank", "vcb", "techcombank", "tcb", "mbbank", "mb bank", "bidv", "agribank", "vpbank", "acb",
		"sacombank", "tpbank", "vib", "shb", "hdbank", "ocb", "msb", "seabank", "eximbank", "lpbank", "vietinbank", "momo",
	}
)

// before is the text on the same line before at, at most n runes, in
// lower case.
func before(text string, at, n int) string {
	start := at
	for i := 0; i < n && start > 0; i++ {
		r, size := utf8.DecodeLastRuneInString(text[:start])
		if r == '\n' || r == '"' {
			break // a line's or a JSON string's words only
		}
		start -= size
	}
	return strings.ToLower(text[start:at])
}

func hasWord(context string, words []string) bool {
	for _, w := range words {
		i := strings.LastIndex(context, w)
		if i < 0 {
			continue
		}
		// A short word stands alone: "tk" is not the end of "stk".
		if i > 0 {
			r, _ := utf8.DecodeLastRuneInString(context[:i])
			if unicode.IsLetter(r) {
				continue
			}
		}
		return true
	}
	return false
}

// numberAt is the number that starts at i: digits with one space, dot or
// dash between them, a + before them, and the positions after each digit.
func numberAt(text string, i int) (ends []int, digits, seps string) {
	j := i
	if strings.HasPrefix(text[j:], "+") {
		j++
	}
	var b strings.Builder
	var sb strings.Builder
	for j < len(text) {
		c := text[j]
		if c >= '0' && c <= '9' {
			b.WriteByte(c)
			j++
			ends = append(ends, j)
			continue
		}
		if (c == ' ' || c == '.' || c == '-') && j+1 < len(text) && text[j+1] >= '0' && text[j+1] <= '9' && b.Len() > 0 {
			sb.WriteByte(c)
			j++
			continue
		}
		break
	}
	return ends, b.String(), sb.String()
}

// shortGroup says whether a number holds a group of one digit between
// its separators, past a leading +84.
func shortGroup(n string) bool {
	n = strings.TrimPrefix(n, "+")
	groups := strings.FieldsFunc(n, func(r rune) bool { return r == ' ' || r == '.' || r == '-' })
	for _, g := range groups {
		if len(g) < 2 {
			return true
		}
	}
	return false
}

// boundedLeft says whether a number may start at i: not inside a word,
// a code, a path or a variable.
func boundedLeft(text string, i int) bool {
	if i == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(text[:i])
	return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_-/.#=@$\\+%", r)
}

// boundedRight says whether a number may end at j: not followed by more
// of it, or by a JSON key's end.
func boundedRight(text string, j int) bool {
	if j >= len(text) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(text[j:])
	if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
		return false
	}
	if (r == '.' || r == '-' || r == '/') && j+1 < len(text) && text[j+1] >= '0' && text[j+1] <= '9' {
		return false
	}
	return !jsonKeyAt(text, j)
}

// numbers finds the phone numbers by their form, and the ID card and
// bank account numbers by the words before them.
func (f *finder) numbers() {
	t := f.text
	for i := 0; i < len(t); i++ {
		c := t[i]
		if (c < '0' || c > '9') && c != '+' && c != '(' {
			continue
		}
		if !boundedLeft(t, i) {
			continue
		}
		start := i
		if c == '(' { // (+84) 912 345 678
			if !strings.HasPrefix(t[i:], "(+84)") {
				continue
			}
			start = i
		}
		next := f.numberFrom(start)
		if next > i {
			i = next - 1
		}
	}
}

// numberFrom reads the number at start and keeps it if it is personal;
// it returns where reading may go on.
func (f *finder) numberFrom(start int) int {
	t := f.text
	i := start
	prefix := ""
	if strings.HasPrefix(t[i:], "(+84)") {
		prefix, i = "+84", i+5
		for i < len(t) && t[i] == ' ' {
			i++
		}
	}
	ends, digits, seps := numberAt(t, i)
	if len(ends) == 0 {
		return start + 1
	}
	plus := prefix != "" || t[i] == '+'
	ctx := before(t, start, 32)
	whole := span{start, ends[len(ends)-1]}
	// An ID card's or a bank account's number, by the words before it.
	if !plus && !strings.Contains(seps, ".") && boundedRight(t, whole.end) && f.free(whole) {
		switch n := len(digits); {
		case hasWord(ctx, idWords) && (n == 9 || n == 12):
			f.add(PersonalIDCard, digits, whole)
			return whole.end
		case hasWord(ctx, bankWords) && n >= 8 && n <= 19:
			f.add(PersonalBank, digits, whole)
			return whole.end
		}
	}
	// A phone number: the first end at which the digits make one. Its
	// groups are two digits or more: 0.9.12345678 is a version.
	if shortGroup(t[i:whole.end]) {
		return whole.end
	}
	least := 10
	if prefix != "" {
		least = 9
	}
	for k, end := range ends {
		d := digits[:k+1]
		if len(d) < least {
			continue
		}
		p, ok := phoneValue(prefix+t[i:end], false)
		if !ok {
			if len(d) >= 12 {
				break
			}
			continue
		}
		s := span{start, end}
		if boundedRight(t, end) && f.free(s) {
			f.add(PersonalPhone, p, s)
			return end
		}
		break
	}
	return whole.end
}

var (
	// streetPattern is a house number and a street's name: "12 Nguyễn
	// Trãi", "Số 7 đường Trần Hưng Đạo", "123/45 Lê Văn Sỹ", "ngõ 5 Phố
	// Huế".
	streetPattern = regexp.MustCompile(`(?:(?i:số|so)\s+)?(?:(?i:ngõ|ngách|hẻm|kiệt|hem|kiet)\s+)?\d{1,5}[A-Za-z]?(?:/\d{1,5}[A-Za-z]?)*` +
		`(?:\s+(?i:ngõ|ngách|hẻm|kiệt)\s+\d{1,5}[A-Za-z]?(?:/\d{1,5}[A-Za-z]?)*)*\s+(?:((?i:đường|phố|duong|pho|đ\.))\s+)?` +
		`\p{Lu}\p{Ll}*(?:\s+(?:\p{Lu}\p{Ll}*|\d{1,2}))*`)
	// streetAfter is what follows a street in an address: its ward,
	// district or city.
	streetAfter   = regexp.MustCompile(`^\s*,\s*(?i:phường|p\.|xã|thị trấn|tt\.|quận|q\.|huyện|h\.|tp\.?|thành phố|tỉnh|thị xã)`)
	addressWords  = []string{"địa chỉ", "dia chi", "address", "đ/c", "đc:", "giao đến", "giao tới", "giao tại", "lấy hàng tại", "nhận hàng tại", "lấy hàng ở", "giao hàng đến"}
	streetKindRun = regexp.MustCompile(`(?i)(?:^|\s)(?:ngõ|ngách|hẻm|kiệt|đường|phố)\s`)
	// adminWords start a ward's, a district's or a city's name, not a
	// street's: Phường 13 Quận 3.
	adminWords = []string{"phường", "quận", "huyện", "xã", "tỉnh", "tp", "tp.", "ấp", "thôn", "tổ", "thành phố", "thị xã", "thị trấn", "khu phố"}
)

// addresses finds a house number and street that the words before it,
// a street word or the ward after it say is an address.
func (f *finder) addresses() {
	for _, m := range streetPattern.FindAllStringIndex(f.text, -1) {
		s := span{m[0], m[1]}
		// The pattern takes words up to five: a name is at most that long.
		value := collapse(f.text[s.start:s.end])
		if len(strings.Fields(value)) > 7 || !boundedLeft(f.text, s.start) || !f.freeAddress(s) || adminName(value) {
			continue
		}
		if hasWord(before(f.text, s.start, 40), addressWords) || streetAfter.MatchString(f.text[s.end:]) ||
			streetKindRun.MatchString(value) {
			f.add(PersonalAddress, value, s)
		}
	}
}

// adminName says whether the first word after a street's number names
// a ward, a district or a city.
func adminName(street string) bool {
	words := strings.Fields(strings.ToLower(street))
	for i, w := range words {
		if strings.ContainsAny(w[:1], "0123456789") || slices.Contains([]string{"số", "so", "ngõ", "ngách", "hẻm", "kiệt"}, w) {
			continue
		}
		two := w
		if i+1 < len(words) {
			two += " " + words[i+1]
		}
		return slices.Contains(adminWords, w) || slices.Contains(adminWords, two)
	}
	return false
}

// freeAddress is free, except that a house number may hold a slash a
// date pattern took (12/3).
func (f *finder) freeAddress(s span) bool {
	if overlaps(f.taken, s) {
		return false
	}
	for _, x := range f.skip {
		if s.start < x.end && x.start < s.end && !datePattern.MatchString(f.text[x.start:x.end]) {
			return false
		}
	}
	return true
}
