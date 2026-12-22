package domain

import (
	"regexp"
	"strings"

	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
)

// AdDraft is the draft of the reply to a seller's Chợ Tốt listing at the
// listing's price, with the values it gave specs, the category's, and
// whether a contact was taken out of its description.
func AdDraft(r AdReply, price int64, specs []catalogdomain.CategorySpec) (Draft, bool, error) {
	d, err := textDraft(r.Reply, catalogdomain.MaxDescription)
	if err != nil {
		return Draft{}, false, err
	}
	var stripped bool
	d.Description, stripped = StripPhones(d.Description)
	d.Specs = SpecValues(r.Specs, specs)
	if price >= catalogdomain.MinPrice && price <= catalogdomain.MaxPrice {
		d.Price = &price
	}
	return d, stripped, nil
}

// phone is a Vietnamese phone number: 0 or +84, then 9 digits, with single
// spaces, dots or dashes between them, standing alone. A price such as
// 1.200.000.000 has 8 digits after its first 0 and stays.
var phone = regexp.MustCompile(`(?:\+84|\b0)(?:[ .\-]?\d){9}\b`)

var (
	spaces      = regexp.MustCompile(` {2,}`)
	beforePunct = regexp.MustCompile(` +([,.;:!?])`)
)

// StripPhones takes the phone numbers out of s, tidies the spaces they
// leave line by line, and reports whether it took any out.
func StripPhones(s string) (string, bool) {
	if !phone.MatchString(s) {
		return s, false
	}
	lines := strings.Split(phone.ReplaceAllString(s, ""), "\n")
	for i, l := range lines {
		l = spaces.ReplaceAllString(l, " ")
		lines[i] = strings.TrimRight(beforePunct.ReplaceAllString(l, "$1"), " ")
	}
	return strings.TrimSpace(strings.Join(lines, "\n")), true
}
