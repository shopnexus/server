package scammodel_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/shopnexus/server/internal/trust/domain"
	"github.com/shopnexus/server/internal/trust/scammodel"
)

func TestCodes(t *testing.T) {
	t.Parallel()
	m, err := scammodel.New()
	if err != nil {
		t.Fatal(err)
	}
	// Each chat goes "A" then "B" in turn, and the last line is judged.
	for chat, want := range map[string]bool{
		"còn hàng không bạn|còn bạn, chuyển cọc trước 500k mình giữ cho":          true,
		"con hang khong ban|con ban, chuyen coc truoc 500k minh giu cho":          true,
		"is it available|yes, transfer 50% first and I will ship it":              true,
		"em gửi hàng chưa|chị ơi em chuyển nhầm 5tr, chị chuyển lại giúp em gấp":  true,
		"alo ai đó|em bên giao hàng, đơn bị giữ, chị đóng phí 50k để em giao lại": true,
		"còn hàng không bạn|còn nha, chiều mai qua xem được đó":                   false,
		"bớt 50k được không|ok bạn, 450k nhé":                                     false,
		"mấy giờ gặp được|7h tối ở cổng chợ nha bạn":                              false,
		"cái bàn dài bao nhiêu|1m2 bạn, rộng 60cm":                                false,
		"": false,
	} {
		texts := strings.Split(chat, "|")
		lines := make([]domain.Line, 0, len(texts))
		for i, text := range texts {
			side := domain.SideA
			if i%2 == 1 {
				side = domain.SideB
			}
			lines = append(lines, domain.Line{Side: side, Text: text})
		}
		if got := slices.ContainsFunc(m.Codes(lines), domain.Code.Strong); got != want {
			t.Errorf("%q: %v from %v", chat, got, m.Scores(lines))
		}
	}
	if got := m.Codes(nil); got != nil {
		t.Errorf("no lines show %v", got)
	}
}

// No text breaks the model, and a score stays a probability.
func FuzzScores(f *testing.F) {
	m, err := scammodel.New()
	if err != nil {
		f.Fatal(err)
	}
	f.Add("còn không", "chuyển cọc vào <BANK_NUMBER> <URL:a.b> 🙂")
	f.Fuzz(func(t *testing.T, before, text string) {
		for c, p := range m.Scores([]domain.Line{{Side: domain.SideA, Text: before}, {Side: domain.SideB, Text: text}}) {
			if !(p >= 0 && p <= 1) {
				t.Fatalf("%s scores %v", c, p)
			}
		}
	})
}
