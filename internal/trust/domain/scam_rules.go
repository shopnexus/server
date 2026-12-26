package domain

import (
	"crypto/hmac"
	"crypto/sha256"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/platform/textkey"
)

// MarkKind is what a scammer has to give the other person and cannot
// reword: where the money goes, or where to reach them.
type MarkKind string

const (
	MarkBank  MarkKind = "bank"
	MarkPhone MarkKind = "phone"
	MarkLink  MarkKind = "link"
)

const (
	// MarkRetention is how long a mark is kept after it was last sent.
	MarkRetention = CheckRetention
	// SharedMin is how many other accounts must have sent a mark for
	// shared_contact: two people of one home may share a number.
	SharedMin = 2
)

// Contact is one bank account, phone number or link of a message, in one
// spelling whatever way it was typed. It stays in memory: only its Mark is
// stored.
type Contact struct {
	Kind  MarkKind
	Value string
}

// Hash is what is stored of c. A phone is often a bank's account number, so
// the same digits have one hash as either.
func (c Contact) Hash(key []byte) []byte {
	space := "number:"
	if c.Kind == MarkLink {
		space = "link:"
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(space + c.Value))
	return m.Sum(nil)
}

// Mark is a Contact that an account sent in a conversation.
type Mark struct {
	Hash           []byte
	Kind           MarkKind
	AccountID      uuid.UUID
	ConversationID uuid.UUID
	SeenAt         time.Time
}

// Finding is what the rules read in one message.
type Finding struct {
	Codes    []Code
	Contacts []Contact
	// Ask is set by an account number the other member asked for and by
	// what someone else sent: ordinary most of the time, so they show no
	// code, but worth the Classifier's read.
	Ask bool
}

// Said is one message as the rules read it.
type Said struct {
	Text string
	// Before is what its sender wrote right before it ("stk mb nhé", then
	// the number), and Other what the other member wrote last.
	Before, Other string
	// QR is what the QR codes in its photos say.
	QR []string
}

func (f *Finding) add(c Code) {
	if !slices.Contains(f.Codes, c) {
		f.Codes = append(f.Codes, c)
	}
}

// Without is f without the contacts drop holds for, and without a code that
// only they showed.
func (f *Finding) Without(drop func(Contact) bool) Finding {
	out := Finding{Ask: f.Ask, Contacts: slices.DeleteFunc(slices.Clone(f.Contacts), drop)}
	for _, c := range f.Codes {
		kind, shown := map[Code]MarkKind{CodeBank: MarkBank, CodeLink: MarkLink}[c]
		if !shown || slices.ContainsFunc(out.Contacts, func(o Contact) bool { return o.Kind == kind }) {
			out.Codes = append(out.Codes, c)
		}
	}
	return out
}

func (f *Finding) contact(k MarkKind, v string) {
	if c := (Contact{Kind: k, Value: v}); !slices.Contains(f.Contacts, c) {
		f.Contacts = append(f.Contacts, c)
	}
}

// Rules finds the signs of a scam that have a fixed form. What needs the
// meaning of a sentence is left to the Classifier.
type Rules struct {
	// own are the marketplace's own hosts, whose links are fine.
	own []string
}

// NewRules builds Rules for the marketplace served at origins.
func NewRules(origins []string) Rules {
	var r Rules
	for _, o := range origins {
		if u, err := url.Parse(o); err == nil && u.Hostname() != "" {
			r.own = append(r.own, u.Hostname())
		}
	}
	return r
}

// Read reads one message.
func (r Rules) Read(m Said) Finding {
	var f Finding
	warns, told := warnsPattern.MatchString(m.Text), toldPattern.MatchString(m.Text)
	wanted := wantsAccount(textkey.Fold(m.Other))
	rest := urlPattern.ReplaceAllStringFunc(emailPattern.ReplaceAllString(m.Text, " "), func(l string) string {
		if told {
			f.Ask = true
		} else if !warns {
			r.link(&f, l)
		}
		return " "
	})
	// Folding turns đ into d, so an amount's unit is spelled out first.
	folded := textkey.Fold(dongPattern.ReplaceAllString(rest, "${1}vnd${2}"))
	context := textkey.Fold(m.Before) + " "
	for _, n := range numbersIn(folded) {
		if n.kind == numberAmount {
			continue
		}
		lead := context + folded[:n.start]
		if n.kind == numberPhone {
			n.digits = "0" + strings.TrimPrefix(strings.TrimPrefix(n.digits, "84"), "0")
		}
		if toBank(lead, folded[n.end:], n.kind == numberPhone) {
			f.Ask = f.Ask || told || wanted
			if told {
				continue // someone else's number
			}
			if !wanted {
				f.add(CodeBank)
			}
			f.contact(MarkBank, n.digits)
		} else if n.kind == numberPhone {
			f.contact(MarkPhone, n.digits)
		}
	}
	for _, c := range m.QR {
		if account, ok := transferQR(c); ok {
			f.add(CodeBank)
			f.contact(MarkBank, account)
		} else if urlPattern.MatchString(c) {
			r.link(&f, strings.TrimSpace(c))
		}
	}
	if !warns && asksSecret(folded) {
		if told {
			f.Ask = true
		} else {
			f.add(CodeSensitive)
		}
	}
	if offAppPattern.MatchString(folded) {
		f.add(CodeOffApp)
	}
	return f
}

var (
	dongPattern = regexp.MustCompile(`(\d)\s?[đĐ]([^\p{L}]|$)`)
	bankPattern = regexp.MustCompile(`\b(?:stk|so tai khoan|so tk|chuyen khoan|ck|banking|vietqr|momo|zalopay|viettel ?money|` +
		`vietcombank|vcb|mb ?bank|mb|techcombank|tcb|acb|bidv|agribank|vpbank|tpbank|sacombank|vietinbank|vib|shb|hdbank|msb|ocb|` +
		`eximbank|seabank|scb|lpbank|cake|timo|ngan hang)\b`)
	// accountPattern joins bankPattern for a number that is no phone.
	accountPattern = regexp.MustCompile(`\b(?:tai khoan|tk|bank)\b`)
	// payPattern joins them for an offer to pay.
	payPattern = regexp.MustCompile(`\b(?:chuyen tien|chuyen lai|gui lai|hoan lai|gui coc|transfer)\b`)
	// callPattern between a bank's name and a phone makes it a number to call.
	callPattern = regexp.MustCompile(`\b(?:sdt|dt|dien thoai|so dien|zalo|lien he|lh|goi|alo|call|phone|hotline)\b`)
	noPattern   = regexp.MustCompile(`\b(?:khong|ko|k|kh|hong|dung|khoi|chua|cam|never|not|don'?t|no)\b`)

	secretPattern = regexp.MustCompile(`\botp\b|\bma xac (?:nhan|thuc|minh)\b|\bcvv\b|\bcvc\b|` +
		`\bmat khau (?:ngan hang|banking|app|the|tai khoan|dang nhap|email|vi)\b|\b(?:verification|security) code\b|` +
		`\bso the\b|\b(?:anh|mat|chup)(?: \w+){0,4} (?:the (?:atm|visa|ngan hang)|cccd|can cuoc)\b|\bcccd (?:mat|2 mat|hai mat)\b`)
	// orderPattern after a code makes it an order's or a parcel's.
	orderPattern = regexp.MustCompile(`^ (?:don|dat hang|van don|giao hang)\b`)
	askPattern   = regexp.MustCompile(`\b(?:gui|cho|doc|cung cap|nhap|xin|chup|send|give|share|tell|enter|xac nhan|can)\b`)
	// afterPattern are the asks that may follow what is asked for.
	afterPattern = regexp.MustCompile(`^(?:gui|cho|doc|cung cap|send|give|share|tell)$`)
	// toldPattern is a member telling what someone else sent or said:
	// "hồi sáng có đứa gửi mình cái link …".
	toldPattern = regexp.MustCompile(`(?i)(?:^|[^\p{L}])(?:(?:đứa|dua|người|nguoi|ngta|nick|ai|nó|hắn|thằng|bọn|shipper)(?: \pL+){0,4} (?:gửi|gui|nhắn|kêu|keu|biểu|xưng|bảo|xin|hỏi|gọi|đòi|yêu cầu|nói|hoi|goi|noi)|` +
		`(?:bị|bi) (?:lừa|lua|mất|xin)|suýt|suyt|từng|vụ|chuyện|` +
		`they(?: \pL+){0,3} (?:sent|wanted|asked)|(?:someone|people|scammers?)(?: \pL+){0,3} (?:sent|send|asks?|asked|asking)|i got (?:one|a))(?:[^\p{L}]|$)`)
	// clausePattern ends the clause a "đừng" speaks for.
	clausePattern = regexp.MustCompile(`[,.;:!?]`)
	// warnsPattern, on text with its marks, is a member warning the other
	// about a scam: "ai xin OTP là lừa đó", "trang này là giả".
	warnsPattern = regexp.MustCompile(`(?i)là (?:trang |web |link )?(?:lừa|giả|scam)([^\p{L}]|$)|(?:trang|web|link) (?:giả|lừa đảo)([^\p{L}]|$)`)

	offAppPattern = regexp.MustCompile(`\b(?:z[ .\-_]?a[ .\-_]?l[ .\-_]?o|zl|telegram|tele|whatsapp|viber|wechat|messenger|facebook|fb)\b`)
)

// bankLead and bankTrail are how far, in bytes of folded text, a bank's
// name may stand before and after its account number.
const (
	bankLead  = 60
	bankTrail = 25
)

// toBank reports whether a number between lead and trail is an account to
// send money to. A phone needs more, since people give one to be called:
// many banks and wallets use it as the account number.
func toBank(lead, trail string, phone bool) bool {
	lead, trail = lead[max(0, len(lead)-bankLead):], trail[:min(len(trail), bankTrail)]
	for _, p := range []*regexp.Regexp{bankPattern, accountPattern} {
		if phone && p == accountPattern {
			break
		}
		if found := p.FindAllStringIndex(lead, -1); found != nil {
			last := found[len(found)-1]
			// "không cần ck, 0912…" is no account.
			if noPattern.MatchString(lead[max(0, last[0]-12):last[0]]) {
				continue
			}
			if !phone || !callPattern.MatchString(lead[last[1]:]) {
				return true
			}
		}
		called := phone && callPattern.MatchString(lead)
		if at := p.FindStringIndex(trail); at != nil && !called && !noPattern.MatchString(trail[:at[0]]) {
			return true
		}
	}
	return false
}

// wantsAccount reports whether folded asks for a number to pay to, or
// offers to pay: "gửi stk đi mình ck lại".
func wantsAccount(folded string) bool {
	for _, p := range []*regexp.Regexp{bankPattern, accountPattern, payPattern} {
		for _, at := range p.FindAllStringIndex(folded, -1) {
			if !noPattern.MatchString(folded[max(0, at[0]-12):at[0]]) {
				return true
			}
		}
	}
	return false
}

// asksSecret reports whether folded asks for a code or a password that
// opens an account, or for a photo of a card or an ID. "Đừng đưa mã OTP cho
// ai" does not.
func asksSecret(folded string) bool {
	for _, at := range secretPattern.FindAllStringIndex(folded, -1) {
		if orderPattern.MatchString(folded[at[1]:]) {
			continue
		}
		from, to := max(0, at[0]-40), min(len(folded), at[1]+30)
		for _, ask := range askPattern.FindAllStringIndex(folded[from:to], -1) {
			// The "xác nhận" of "mã xác nhận" asks for nothing.
			if from+ask[0] >= at[0] && from+ask[1] <= at[1] {
				continue
			}
			word := folded[from+ask[0] : from+ask[1]]
			if from+ask[0] >= at[1] && !afterPattern.MatchString(word) {
				continue
			}
			clause := folded[:from+ask[0]]
			if ends := clausePattern.FindAllStringIndex(clause, -1); ends != nil {
				clause = clause[ends[len(ends)-1][1]:]
			}
			// "nếu không phải bạn, gửi mã" still asks.
			if !noPattern.MatchString(strings.ReplaceAll(clause, "khong phai", "")) {
				return true
			}
		}
	}
	return false
}

// numberKind is what a run of digits is.
type numberKind int

const (
	numberAmount numberKind = iota
	numberPhone
	numberLong // a bank account or a card, by its length
)

type number struct {
	start, end int
	digits     string
	kind       numberKind
}

// transferQR reads the account of a Vietnamese bank transfer code: EMVCo
// fields, the napas ID in field 38, its account in 01 under 01.
func transferQR(code string) (account string, ok bool) {
	info := tlv(tlv(code, "38"), "01")
	if !strings.Contains(tlv(code, "38"), "A000000727") {
		return "", false
	}
	account = tlv(info, "01")
	return account, account != ""
}

// tlv is the value of field id in fields of a 2-digit ID, a 2-digit length
// and a value; empty without one or when s is no such list.
func tlv(s, id string) string {
	for len(s) >= 4 {
		n, err := strconv.Atoi(s[2:4])
		if err != nil || n < 0 || 4+n > len(s) {
			return ""
		}
		if s[:2] == id {
			return s[4 : 4+n]
		}
		s = s[4+n:]
	}
	return ""
}

var (
	// knownHosts are sites people send in an ordinary deal; their subdomains
	// count too.
	knownHosts = []string{
		"ghn.vn", "ghtk.vn", "giaohangtietkiem.vn", "viettelpost.vn", "viettelpost.com.vn", "vnpost.vn", "jtexpress.vn",
		"chotot.com", "shopee.vn", "shope.ee", "lazada.vn", "tiki.vn", "tiktok.com", "facebook.com", "fb.com", "m.me", "zalo.me",
		"youtube.com", "youtu.be", "google.com", "maps.app.goo.gl", "instagram.com", "vnpay.vn", "momo.vn", "zalopay.vn",
		"vietcombank.com.vn", "mbbank.com.vn", "techcombank.com", "bidv.com.vn", "agribank.com.vn", "vietinbank.vn",
	}
	// openHosts let anyone put up a page, form or redirect, so the host says
	// nothing about who made it.
	openHosts = []string{
		"docs.google.com", "sites.google.com", "forms.gle", "weebly.com", "wixsite.com", "blogspot.com", "vercel.app", "netlify.app",
		"github.io", "web.app", "firebaseapp.com", "pages.dev", "bit.ly", "tinyurl.com", "cutt.ly", "is.gd", "rb.gy", "shorturl.at",
		"goo.gl", "ow.ly", "t.ly", "s.id",
	}
	// baitPattern is a host that borrows a carrier's, a bank's or a payment
	// page's name.
	baitPattern = regexp.MustCompile(`ghn|ghtk|giaohang|viettelpost|vnpost|jtexpress|shopee|lazada|chotot|vietcombank|vietinbank|techcombank|` +
		`mbbank|bidv|agribank|momo|zalopay|vnpay|nganhang|ebank|ibank|thanhtoan|payment|xacthuc|xacminh|xacnhan|verify|nhanqua|` +
		`trungthuong|nhantien|vandon|tracking|(?:^|[.\-])pay(?:[.\-]|$)`)
	riskyTLD = regexp.MustCompile(`\.(?:top|xyz|icu|cc|tk|ml|ga|cf|gq|buzz|click|cyou|sbs|cfd|vip|rest)$`)
)

// under is the length of the longest of hosts that host is or is a
// subdomain of, 0 for none.
func under(host string, hosts []string) int {
	longest := 0
	for _, h := range hosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			longest = max(longest, len(h))
		}
	}
	return longest
}

// link adds suspicious_link for a link that hides where it goes or borrows
// another's name. A shop's own unknown page is not one.
func (r Rules) link(f *Finding, link string) {
	raw := link
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	_, ipErr := netip.ParseAddr(host)
	// docs.google.com is open though google.com is known, and
	// maps.app.goo.gl known though goo.gl is open: the longer name wins.
	known := under(host, knownHosts)
	open := under(host, openHosts) > known
	if open && slices.Contains(openHosts, host) && strings.Trim(u.EscapedPath(), "/") == "" {
		return // the service's own name: "link bit.ly đừng bấm"
	}
	switch {
	case under(host, r.own) > 0:
		return
	case open, ipErr == nil, u.User != nil, strings.Contains(host, "xn--"):
	case known > 0:
		return
	case riskyTLD.MatchString(host), baitPattern.MatchString(host), r.borrows(host):
	default:
		return
	}
	f.add(CodeLink)
	if open {
		// Everyone's pages share the host, so the path tells them apart.
		host += strings.TrimSuffix(u.EscapedPath(), "/")
	}
	f.contact(MarkLink, host)
}

// borrows reports whether host has the name of one of the marketplace's
// hosts without being one.
func (r Rules) borrows(host string) bool {
	return slices.ContainsFunc(r.own, func(h string) bool {
		name, _, _ := strings.Cut(h, ".")
		return len(name) >= 5 && strings.Contains(host, name)
	})
}
