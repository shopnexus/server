package reader_test

import (
	"slices"
	"strings"
	"sync"
	"testing"

	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/discovery/domain"
	"github.com/shopnexus/server/internal/discovery/reader"
)

var shared = sync.OnceValues(reader.New)

func read(t *testing.T, q string) domain.Reading {
	t.Helper()
	r, err := shared()
	if err != nil {
		t.Fatal(err)
	}
	return r.Read(q)
}

func TestReadPrice(t *testing.T) {
	t.Parallel()
	for q, want := range map[string]struct {
		lo, hi int64
		text   string
	}{
		"xe đạp dưới 3 triệu":        {0, 3_000_000, "xe đạp"},
		"xe dap duoi 3tr":            {0, 3_000_000, "xe đạp"},
		"tủ lạnh 2 - 3 triệu":        {2_000_000, 3_000_000, "tủ lạnh"},
		"sofa 500k-1tr":              {500_000, 1_000_000, "sofa"},
		"laptop trên 5tr5":           {5_500_000, 0, "laptop"},
		"iphone 13 tầm 10tr":         {8_000_000, 12_000_000, "iPhone 13"},
		"laptop 10tr":                {8_000_000, 12_000_000, "laptop"},
		"road bike under 5m":         {0, 5_000_000, "xe đạp đua"},
		"xe đạp dưới 1.000.000":      {0, 1_000_000, "xe đạp"},
		"xe đạp dưới 1.500.000đ":     {0, 1_500_000, "xe đạp"},
		"xe đạp dưới 5000000":        {0, 5_000_000, "xe đạp"},
		"pin dự phòng 20000 mah":     {0, 0, "pin dự phòng 20000 mah"},
		"xe máy chạy 5000km":         {0, 0, "xe máy chạy 5000km"},
		"tủ lạnh trên 200 lít":       {0, 0, "tủ lạnh trên 200 lít"},
		"cửa hàng 0912345678 xe đạp": {0, 0, "cửa hàng 0912345678 xe đạp"},
	} {
		if r := read(t, q); r.PriceMin != want.lo || r.PriceMax != want.hi || r.Text != want.text {
			t.Errorf("%q: %d–%d %q", q, r.PriceMin, r.PriceMax, r.Text)
		}
	}
}

func TestReadParts(t *testing.T) {
	t.Parallel()
	cond := func(c ...catalogdomain.Condition) []catalogdomain.Condition { return c }
	for q, want := range map[string]domain.Reading{
		"xe wave cũ o da nang": {Typed: "xe wave", Place: "Đà Nẵng", Conditions: cond(catalogdomain.ConditionUsed)},
		"iphone 13 99% hcm":    {Typed: "iphone 13", Place: "Hồ Chí Minh", Conditions: cond(catalogdomain.ConditionLikeNew)},
		"ghế gỗ gần tôi":       {Typed: "ghế gỗ", NearMe: true},
		"ghe go near me":       {Typed: "ghe go", NearMe: true},
		"xe đạp mới đăng":      {Typed: "xe đạp", Fresh: true},
		"xe đạp thương lượng":  {Typed: "xe đạp", Offers: true},
		// Parts of a name are not a condition, a place or a wish.
		"cu sac nhanh":    {Typed: "cu sac nhanh"},
		"new balance 530": {Typed: "new balance 530"},
		"thuốc bổ gan":    {Typed: "thuốc bổ gan"},
		"Huế":             {Typed: "Huế"},
		"ip13 prm":        {Typed: "iphone 13 pro max"},
	} {
		r := read(t, q)
		if r.Typed != want.Typed || r.Place != want.Place || !slices.Equal(r.Conditions, want.Conditions) ||
			r.NearMe != want.NearMe || r.Fresh != want.Fresh || r.Offers != want.Offers {
			t.Errorf("%q: %+v", q, r)
		}
	}
}

func TestReadFixesWords(t *testing.T) {
	t.Parallel()
	for q, want := range map[string]string{
		"xe dap tre em": "xe đạp trẻ em",
		"tu lanh":       "tủ lạnh",
		"office chair":  "ghế văn phòng",
		"iphnoe 13":     "iPhone 13",
		"xe đạp":        "xe đạp",
	} {
		if r := read(t, q); r.Text != want {
			t.Errorf("%q: %q, want %q", q, r.Text, want)
		}
	}
}

func TestReadCategory(t *testing.T) {
	t.Parallel()
	for q, want := range map[string]string{
		"xe dap":              "vehicles.bicycle",
		"iphone 12":           "phones.iphone",
		"ốp lưng iphone 12":   "phones.accessories",
		"baby stroller":       "baby.stroller",
		"laptop choi game":    "laptop.gaming",
		"ban phim co laptop?": "laptop.parts",
	} {
		r := read(t, q)
		if len(r.Categories) == 0 || r.Categories[0].Code != want {
			t.Errorf("%q: %+v, want %s", q, r.Categories, want)
		}
		if !slices.IsSortedFunc(r.Categories, func(a, b domain.Guess) int {
			if a.P > b.P {
				return -1
			}
			return 1
		}) {
			t.Errorf("%q: not likeliest first: %+v", q, r.Categories)
		}
	}
}

// Whatever people paste in reads without failing, and nothing of it is lost.
func TestReadAnything(t *testing.T) {
	t.Parallel()
	for _, q := range []string{"?", "💥💥", "\x00", "5tr", "dưới", "日本語", strings.Repeat("xe đạp ", 40), "a\u0301\u0301", "\xff\xfe"} {
		if r := read(t, q); r.Typed == "" || r.Text == "" {
			t.Errorf("%q reads as nothing: %+v", q, r)
		}
	}
	long := strings.Repeat("a", 300)
	if r := read(t, long); r.Text != long {
		t.Errorf("a long query is cut: %q", r.Text)
	}
}

func FuzzRead(f *testing.F) {
	r, err := shared()
	if err != nil {
		f.Fatal(err)
	}
	f.Add("xe dap duoi 3tr o ha noi")
	f.Fuzz(func(t *testing.T, q string) {
		if strings.TrimSpace(q) != "" && r.Read(q).Text == "" {
			t.Fatalf("%q reads as nothing", q)
		}
	})
}

func BenchmarkRead(b *testing.B) {
	r, err := shared()
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		r.Read("ghe van phong cu duoi 1 trieu o ha noi")
	}
}
