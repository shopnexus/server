package domain_test

import (
	"bytes"
	"slices"
	"testing"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/trust/domain"
)

var rules = domain.NewRules([]string{"https://shopnexus.id.vn"})

// Messages that show a sign, and ordinary ones a sign must not be read in.
func TestRulesRead(t *testing.T) {
	t.Parallel()
	bank, link, sensitive, offApp := domain.CodeBank, domain.CodeLink, domain.CodeSensitive, domain.CodeOffApp
	for text, want := range map[string][]domain.Code{
		"STK 0071000123456 Vietcombank Nguyen Van A": {bank},
		"stk: 1903 2345 6789 01, techcombank":        {bank},
		"0071000123456 - VCB":                        {bank},
		"MB 0912345678 Trần B":                       {bank},
		"momo 0912 345 678 nha b":                    {bank},
		"bạn ck vào 0912345678 giúp mình":            {bank},

		"không cần ck trước nhé, 0912345678 ạ":              nil,
		"nhận hàng rồi ck cũng được, sđt 0912345678":        nil,
		"sđt em 0912345678, ngân hàng nào cũng gần đó":      nil,
		"imei 356938035643809 máy chính hãng":               nil,
		"chuyển khoản hay tiền mặt đều được, giá 15000000đ": nil,
		"mã vận đơn 8412345678901":                          nil,
		"máy ram 8gb, 256gb, pin 90%":                       nil,

		"cho em xin mã OTP vừa gửi về máy":           {sensitive},
		"bạn đọc mã xác nhận giúp shop":              {sensitive},
		"send me the verification code":              {sensitive},
		"đừng gửi mã OTP cho ai nhé":                 nil,
		"mã này là mã xác nhận, đừng đọc cho ai nha": nil,
		"ai bảo gửi lại mã OTP là lừa đó":            nil,
		"trang vietcombank-khuyenmai.xyz là giả nha": nil,
		"link bit.ly này đừng bấm nha":               nil,
		"đọc mã OTP cho em, đừng cho ai khác biết":   {sensitive},
		"không phải bạn thì gửi mã OTP để hủy":       {sensitive},
		"chụp mặt trước thẻ CCCD gửi mình nhé":       {sensitive},
		"cho mình xin số thẻ để chuyển tiền":         {sensitive},
		"bạn gửi mã xác nhận đơn hàng cho mình với":  nil,
		"gửi mình mật khẩu máy với, máy đang khoá":   nil,

		"kb zalo mình nhé":           {offApp},
		"ib z.a.l.o nha":             {offApp},
		"xem thêm ảnh trên facebook": {offApp},
		"loại này tê lê phím cơ":     nil,

		"nhận tiền tại https://ghn-nhantien.com/abc":       {link},
		"vào vietcombank.xacthuc-the.xyz/login":            {link},
		"https://bit.ly/3xYz":                              {link},
		"https://shopnexus-support.com/pay":                {link},
		"điền form https://docs.google.com/forms/d/e/1FAI": {link},
		"http://103.20.1.7/pay":                            {link},
		"xem tin https://shopnexus.id.vn/listings/1":       nil,
		"tra đơn https://donhang.ghn.vn/?order_code=ABC":   nil,
		"https://www.hoaphat.com.vn/ban-hoc":               nil,
		"https://maps.app.goo.gl/abcd gặp ở đây nhé":       nil,
		"https://s.shopee.vn/abc":                          nil,
		"còn hàng không bạn":                               nil,
	} {
		got := rules.Read(domain.Said{Text: text})
		if !slices.Equal(got.Codes, want) {
			t.Errorf("%q: %v, want %v", text, got.Codes, want)
		}
	}
}

// A number belongs to what its sender wrote right before, and a phone is
// kept as one spelling, the same as when it is a bank's account.
func TestRulesContacts(t *testing.T) {
	t.Parallel()
	if got := rules.Read(domain.Said{Text: "0071000123456", Before: "stk vcb nhé"}); !slices.Equal(got.Codes, []domain.Code{domain.CodeBank}) ||
		!slices.Equal(got.Contacts, []domain.Contact{{Kind: domain.MarkBank, Value: "0071000123456"}}) {
		t.Fatalf("a number after its bank: %+v", got)
	}
	call := rules.Read(domain.Said{Text: "gọi +84 912 345 678 nhé"})
	momo := rules.Read(domain.Said{Text: "momo 0912.345.678"})
	if len(call.Contacts) != 1 || call.Contacts[0] != (domain.Contact{Kind: domain.MarkPhone, Value: "0912345678"}) || len(momo.Contacts) != 1 {
		t.Fatalf("phones: %+v %+v", call, momo)
	}
	key := []byte("a key")
	if h := call.Contacts[0].Hash(key); len(h) != 32 || !bytes.Equal(h, momo.Contacts[0].Hash(key)) ||
		bytes.Equal(h, call.Contacts[0].Hash([]byte("another"))) {
		t.Fatal("hashes")
	}
	// A page anyone can make is told apart by its path, a site by its host.
	if got := rules.Read(domain.Said{Text: "https://bit.ly/3xYz/ http://www.ghn-nhantien.com/u/1?a=2"}).Contacts; !slices.Equal(got, []domain.Contact{
		{Kind: domain.MarkLink, Value: "bit.ly/3xYz"}, {Kind: domain.MarkLink, Value: "ghn-nhantien.com"},
	}) {
		t.Fatalf("links: %+v", got)
	}
}

// A number the other member asked for, and what someone else sent, warn
// nobody and go to the model; the number is still kept.
func TestRulesAsk(t *testing.T) {
	t.Parallel()
	for other, wanted := range map[string]bool{
		"gửi stk đi mình ck lại": true, "chuyển khoản được không bạn": true, "momo hay ngân hàng": true,
		"mình không ck trước đâu": false, "còn hàng không": false, "": false,
	} {
		got := rules.Read(domain.Said{Text: "0071000123456 vcb nha", Other: other})
		if got.Ask != wanted || (len(got.Codes) == 0) != wanted || len(got.Contacts) != 1 {
			t.Errorf("after %q: %+v", other, got)
		}
	}
	for _, text := range []string{
		"hồi sáng có đứa gửi mình cái link nhantien-ship.top", "có nick lạ nhắn kêu ck vô 0071000123456 vcb",
	} {
		if got := rules.Read(domain.Said{Text: text}); !got.Ask || len(got.Codes) > 0 || len(got.Contacts) > 0 {
			t.Errorf("%q: %+v", text, got)
		}
	}
	if got := rules.Read(domain.Said{Text: "stk 0071000123456 vcb, người nhận Nguyen Van A"}); len(got.Codes) != 1 {
		t.Errorf("the receiver's name: %+v", got)
	}
}

// The QR code of a bank transfer names the account; another QR code is
// read as the link it holds.
func TestRulesQR(t *testing.T) {
	t.Parallel()
	const transfer = "00020101021238570010A00000072701270006970436011300710001234560208QRIBFTTA53037045802VN63041234"
	got := rules.Read(domain.Said{QR: []string{transfer}})
	if !slices.Equal(got.Codes, []domain.Code{domain.CodeBank}) || len(got.Contacts) != 1 || got.Contacts[0].Value != "0071000123456" {
		t.Fatalf("transfer: %+v", got)
	}
	for code, want := range map[string]int{
		"https://ghn-nhantien.com/a": 1, "https://shopnexus.id.vn/listings/1": 0, "WIFI:S:home;P:12345678;;": 0,
		"0002": 0, "3899": 0, "38-1": 0, "": 0,
	} {
		if got := rules.Read(domain.Said{QR: []string{code}}); len(got.Codes) != want {
			t.Errorf("%q: %+v", code, got)
		}
	}
}

func FuzzRulesRead(f *testing.F) {
	f.Add("stk 0071000123456 vcb https://bit.ly/a", "momo", "38570010A000000727")
	f.Fuzz(func(_ *testing.T, text, before, code string) {
		_ = rules.Read(domain.Said{Text: text, Before: before, Other: code, QR: []string{code}})
	})
}

// A weak sign alone warns nobody; it joins once a strong one is there, and
// a new weak one does not undo a dismissal.
func TestWarningNeedsAStrongSign(t *testing.T) {
	t.Parallel()
	at0 := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	w := domain.NewWarning(uuid.NewV7(), uuid.NewV7())
	if w.Raise([]domain.Code{domain.CodePressure, domain.CodeOffApp}, nil, at0, nil) || w.Raised() {
		t.Fatalf("weak signs raised %+v", w.Signals())
	}
	if !w.Raise([]domain.Code{domain.CodePressure, domain.CodeBank}, nil, at0, nil) || !w.Raised() ||
		w.Signals()[0].Code != domain.CodeBank || len(w.Signals()) != 2 {
		t.Fatalf("%+v", w.Signals())
	}
	w.Dismiss(at0.Add(1))
	if !w.Raise([]domain.Code{domain.CodeOffApp}, nil, at0.Add(2), nil) || !w.Dismissed() {
		t.Fatalf("a weak sign after the dismissal: %+v", w.State())
	}
}
