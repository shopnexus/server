package domain_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/shopnexus/server/internal/agent/domain"
)

func found(text string) []string {
	list := domain.FindPersonal(text)
	out := make([]string, 0, len(list))
	for _, p := range list {
		out = append(out, fmt.Sprintf("%s %s @%s", p.Kind, p.Value, text[p.Start:p.End]))
	}
	return out
}

func TestFindPersonal(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		text string
		want []string
	}{
		// Phones, by their form.
		{"mobile 09x", "Khách gọi 0912345678 lúc chiều", []string{"phone +84912345678 @0912345678"}},
		{"mobile 03x spaced", "sđt: 0386 123 456", []string{"phone +84386123456 @0386 123 456"}},
		{"mobile 08x dotted", "LH 0868.123.456 nhé", []string{"phone +84868123456 @0868.123.456"}},
		{"mobile 07x dashed", "phone 0765-432-109", []string{"phone +84765432109 @0765-432-109"}},
		{"mobile 05x", "zalo 0587654321", []string{"phone +84587654321 @0587654321"}},
		{"+84", "call +84 912 345 678 today", []string{"phone +84912345678 @+84 912 345 678"}},
		{"+84 bare", "+84987654321", []string{"phone +84987654321 @+84987654321"}},
		{"(+84)", "Hotline (+84) 912 345 678", []string{"phone +84912345678 @(+84) 912 345 678"}},
		{"landline", "Cửa hàng: 028 3822 1234", []string{"phone +842838221234 @028 3822 1234"}},
		{"two phones", "0912345678, 0987654321", []string{"phone +84912345678 @0912345678", "phone +84987654321 @0987654321"}},
		{"in a table", "| Nguyễn Văn A | 0912345678 | COD |", []string{"phone +84912345678 @0912345678"}},
		// Emails.
		{"email", "gửi về Lan.Nguyen@Gmail.com nhé", []string{"email lan.nguyen@gmail.com @Lan.Nguyen@Gmail.com"}},
		{"email subdomain", "a.b+shop@mail.example.com.vn", []string{"email a.b+shop@mail.example.com.vn @a.b+shop@mail.example.com.vn"}},
		// JSON keys.
		{"json phone", `{"name":"Lan","phone":"+84912345678"}`, []string{"phone +84912345678 @+84912345678"}},
		{"json phone 84", `{"phone_number": "84912345678"}`, []string{"phone +84912345678 @84912345678"}},
		{"json sdt", `{"sdt":"0912 345 678"}`, []string{"phone +84912345678 @0912 345 678"}},
		{"json phone not a phone", `{"phone":"N/A"}`, nil},
		{"json email", `{"email":"lan@example.com"}`, []string{"email lan@example.com @lan@example.com"}},
		{"json street", `{"street":"12 Nguyễn Trãi","commune":"Phường Bến Thành","province":"TP. Hồ Chí Minh"}`, []string{"address 12 Nguyễn Trãi @12 Nguyễn Trãi"}},
		{"json address line", `{"address":"123/45 Lê Văn Sỹ, Phường 13, Quận 3, TP.HCM"}`, []string{"address 123/45 Lê Văn Sỹ @123/45 Lê Văn Sỹ"}},
		{"json address no number", `{"address":"Chợ Bến Thành"}`, nil},
		{"json address id", `{"address_id":"a3c1e0b2-4f5d-4e6a-9b7c-8d9e0f1a2b3c"}`, nil},
		{"json ip address", `{"ip_address":"10.0.0.12"}`, nil},
		{"json email address", `{"email_address":"lan@example.com"}`, []string{"email lan@example.com @lan@example.com"}},
		{"json bank", `{"bank_account":"0071 0012 34567"}`, []string{"bank_account 0071001234567 @0071 0012 34567"}},
		{"json account number", `{"accountNumber":"19036789012345"}`, []string{"bank_account 19036789012345 @19036789012345"}},
		{"json id 12", `{"id_number":"079203001234"}`, []string{"id_card 079203001234 @079203001234"}},
		{"json cccd 9", `{"cmnd":"025123456"}`, []string{"id_card 025123456 @025123456"}},
		{"json id 10 digits", `{"id_number":"0792030012"}`, nil},
		{"json escaped", `{"street":"12 \"Nguyễn\" Trãi"}`, []string{`address 12 "Nguyễn" Trãi @12 \"Nguyễn\" Trãi`}},
		// ID and bank numbers, by the words before them.
		{"cccd", "CCCD: 079203001234", []string{"id_card 079203001234 @079203001234"}},
		{"cmnd 9", "Số CMND 025123456 cấp tại TP.HCM", []string{"id_card 025123456 @025123456"}},
		{"căn cước", "căn cước công dân số 001099012345", []string{"id_card 001099012345 @001099012345"}},
		{"stk", "STK 0071001234567 Vietcombank", []string{"bank_account 0071001234567 @0071001234567"}},
		{"bank name", "Techcombank 1903 6789 0123 45", []string{"bank_account 19036789012345 @1903 6789 0123 45"}},
		{"số tài khoản", "số tài khoản: 123456789012", []string{"bank_account 123456789012 @123456789012"}},
		// Streets.
		{"street with ward", "Giao tới 12 Nguyễn Trãi, Phường Bến Thành, Quận 1", []string{"address 12 Nguyễn Trãi @12 Nguyễn Trãi"}},
		{"street word", "Số 7 đường Trần Hưng Đạo", []string{"address Số 7 đường Trần Hưng Đạo @Số 7 đường Trần Hưng Đạo"}},
		{"alley", "địa chỉ: ngõ 5 Phố Huế, Hai Bà Trưng", []string{"address ngõ 5 Phố Huế @ngõ 5 Phố Huế"}},
		{"slash number", "Địa chỉ 123/45 Lê Văn Sỹ, P.13, Q.3", []string{"address 123/45 Lê Văn Sỹ @123/45 Lê Văn Sỹ"}},
		{"street named like a city", "12 Thành Thái, Phường 14, Quận 10", []string{"address 12 Thành Thái @12 Thành Thái"}},
		{"house letter", "giao đến 45A Hai Bà Trưng, Q. 1", []string{"address 45A Hai Bà Trưng @45A Hai Bà Trưng"}},
		{"address line in text", "Nguyễn Văn A, 0912345678, 12 Lý Thường Kiệt, Phường Tân Định", []string{
			"phone +84912345678 @0912345678", "address 12 Lý Thường Kiệt @12 Lý Thường Kiệt",
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := found(c.text); !slices.Equal(got, c.want) {
				t.Errorf("%q\n got %q\nwant %q", c.text, got, c.want)
			}
		})
	}
}

// TestFindPersonalLeavesAlone holds what looks like personal data but is
// not: what the agent works with.
func TestFindPersonalLeavesAlone(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"order a3c1e0b2-4f5d-4e6a-9b7c-8d9e0f1a2b3c",
		"listing 0198f1a2-7b3c-7def-8123-456789abcdef is active",
		"deal SN-7 and ticket T-104 and order #10234",
		"order ORD-0912345678",
		"total 1.250.000 ₫ and 2,450,000 VND",
		"price 199000 đ, sold 1234567890 times",
		"created 2026-12-09T08:15:42Z, due 09/12/2026, at 14:30",
		"unix 1765267200 and 1765267200123",
		"https://shop.example.com/orders/0912345678?ref=0987654321",
		`{"0912345678": true}`,
		`{"order_id":"0912345678"}`,
		`{"amount": 912345678, "quantity": 3}`,
		"tracking GHN 0912345678X1",
		"version 0.9.12345678",
		"$PHONE_1 and [hidden: PHONE_1]",
		"10 sản phẩm, 3 đơn, 25 Khách Hàng",
		"Quận 1, TP. Hồ Chí Minh",
		"Phường 13 Quận 3, TP. Hồ Chí Minh",
		"giao đến 5 Thành Phố Lớn",
		`{"tracking_code":"0912345678"}`,
		`{"sku":"0912345678", "quantity": 912345678}`,
		`{"phone": "hidden"}`,
		"12 Days of Sale",
		"id 079203001234 is a 12-digit number with no word for it",
		"account 0071001234567 without a bank word stays",
		"a@b",
		"short 091234567",
	} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			if got := found(text); len(got) > 0 {
				t.Errorf("%q: found %q", text, got)
			}
		})
	}
}

func TestGuardName(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"PHONE_1": true, "EMAIL_20": true, "BANK_ACCOUNT_3": true, "ID_CARD_4": true, "ADDRESS_12": true,
		"PHONE": false, "PHONE_0": false, "PHONE_X": false, "MY_PHONE_1": false, "API_KEY": false,
	} {
		if domain.GuardName(name) != want {
			t.Errorf("GuardName(%s) = %v", name, !want)
		}
	}
	if k, ok := domain.KindOfName("BANK_ACCOUNT_2"); !ok || k != domain.PersonalBank {
		t.Errorf("KindOfName = %s, %v", k, ok)
	}
}

// In JSON only string values are read, each on its own or by its key; a
// number and a key never change.
func TestFindPersonalJSON(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		text string
		want []string
	}{
		{"a bank word in another field", `{"bank":"vcb","balance":25000000}`, nil},
		{"a bank word in another field, as text", `{"note":"vcb","account":"19036789012345 "}`, nil},
		{"a number is never read", `{"stk":"x","n":19036789012345,"phone":912345678}`, nil},
		{"words in the same string", `{"note":"stk 0071001234567 Vietcombank"}`, []string{"bank_account 0071001234567 @0071001234567"}},
		{"nested under a key", `{"customer":{"phone":"0912 345 678","name":"Lan"}}`, []string{"phone +84912345678 @0912 345 678"}},
		{"an array under a phone key", `{"phones":["0912345678","+84987654321"]}`, []string{"phone +84912345678 @0912345678", "phone +84987654321 @+84987654321"}},
		{"a phone key holding two", `{"phone":"0912345678 hoặc 0987654321"}`, []string{"phone +84912345678 @0912345678", "phone +84987654321 @0987654321"}},
		{"a key is never read", `{"0912345678":"x"}`, nil},
		{"an id key", `{"order_id":"0912345678","street":"12 Nguyễn Trãi, Phường Bến Thành"}`, []string{"address 12 Nguyễn Trãi @12 Nguyễn Trãi"}},
		{"a short email", `{"note":"gửi a@b.vn"}`, []string{"email a@b.vn @a@b.vn"}},
		{"not JSON", `stk 0071001234567`, []string{"bank_account 0071001234567 @0071001234567"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			list := domain.FindPersonalJSON(c.text)
			got := make([]string, 0, len(list))
			for _, p := range list {
				got = append(got, fmt.Sprintf("%s %s @%s", p.Kind, p.Value, c.text[p.Start:p.End]))
			}
			if len(c.want) == 0 && len(got) == 0 {
				return
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("%q\n got %q\nwant %q", c.text, got, c.want)
			}
		})
	}
}

// A context word in another JSON string of a compact line is not this
// number's.
func TestFindPersonalContextStopsAtAQuote(t *testing.T) {
	t.Parallel()
	if got := found(`{"bank":"vcb","balance":25000000}`); len(got) > 0 {
		t.Errorf("found %q", got)
	}
}

func TestDigestForm(t *testing.T) {
	t.Parallel()
	nfd := "12 Nguyễn Trãi"
	for _, v := range []string{"12 Nguyễn Trãi", "Số 12  nguyễn trãi", nfd, "số 12 NGUYỄN TRÃI"} {
		if got := domain.DigestForm(domain.PersonalAddress, v); got != "12 nguyễn trãi" {
			t.Errorf("%q: %q", v, got)
		}
	}
	if got := domain.DigestForm(domain.PersonalPhone, "+84912345678"); got != "+84912345678" {
		t.Errorf("phone %q", got)
	}
}

func TestKeptForm(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		kind domain.PersonalKind
		in   string
		want string
		ok   bool
	}{
		{domain.PersonalPhone, "0912 345 678", "+84912345678", true},
		{domain.PersonalPhone, "+84912345678", "+84912345678", true},
		{domain.PersonalPhone, "12345", "", false},
		{domain.PersonalEmail, " Lan@Example.com ", "lan@example.com", true},
		{domain.PersonalAddress, " 12  Nguyễn Trãi ", "12 Nguyễn Trãi", true},
		{domain.PersonalAddress, " ", "", false},
		{domain.PersonalBank, "0071001234567", "", false},
	} {
		if got, ok := domain.KeptForm(c.kind, c.in); got != c.want || ok != c.ok {
			t.Errorf("%s %q: %q %v", c.kind, c.in, got, ok)
		}
	}
}
