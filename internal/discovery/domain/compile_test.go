package domain_test

import (
	"math"
	"slices"
	"testing"
	"time"

	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/discovery/domain"
	"github.com/shopnexus/server/internal/platform/locale"
)

var (
	now    = time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC)
	hanoi  = catalogdomain.Point{Lat: 21.02, Lng: 105.84}
	origin = catalogdomain.Point{Lat: 10.77, Lng: 106.70}
	vocab  = domain.Vocabulary{
		Categories: map[string]string{
			"vehicles": "Xe cộ", "vehicles.bicycle": "Xe đạp", "sports": "Thể thao",
			"phones": "Điện thoại", "phones.iphone": "iPhone", "phones.accessories": "Phụ kiện",
		},
		Places: map[string]catalogdomain.Point{"Hà Nội": hanoi},
	}
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func boosts(c domain.Compiled, kind catalogdomain.BoostKind) []catalogdomain.Boost {
	var out []catalogdomain.Boost
	for _, b := range c.Boosts {
		if b.Kind == kind {
			out = append(out, b)
		}
	}
	return out
}

func chipIDs(c domain.Compiled) []string {
	out := make([]string, 0, len(c.Chips))
	for _, ch := range c.Chips {
		out = append(out, ch.ID)
	}
	return out
}

func labels(c domain.Compiled) []string {
	out := make([]string, 0, len(c.Chips))
	for _, ch := range c.Chips {
		out = append(out, ch.Label)
	}
	return out
}

func compile(r domain.Reading, hybrid bool) domain.Compiled {
	return domain.Compile(r, vocab, &origin, now, hybrid)
}

func TestCompileWords(t *testing.T) {
	t.Parallel()
	// Only diacritics differ: both are searched, with no chip.
	c := compile(domain.Reading{Typed: "xe dap", Text: "xe đạp"}, true)
	if len(c.Phrases) != 2 || c.Phrases[0].Text != "xe đạp" || !near(c.Phrases[0].Weight, 1) || !c.Phrases[0].Folded ||
		c.Phrases[1].Text != "xe dap" || !near(c.Phrases[1].Weight, 0.5) || len(c.Boosts) != 0 || len(c.Chips) != 0 {
		t.Fatalf("%+v", c)
	}
	if c = compile(domain.Reading{Typed: "Xe Đạp", Text: "xe đạp"}, true); len(c.Phrases) != 1 {
		t.Fatalf("the same words twice: %+v", c.Phrases)
	}
	// Other words: the person sees them and may take their own back.
	r := domain.Reading{Typed: "iphnoe", Text: "iPhone"}
	if c = compile(r, true); !slices.Equal(chipIDs(c), []string{"phrase-0"}) || c.Chips[0].Label != "iPhone" {
		t.Fatalf("%+v", c.Chips)
	}
	if c = compile(r.Without([]string{"phrase-0"}), true); len(c.Phrases) != 1 || c.Phrases[0].Text != "iphnoe" || len(c.Chips) != 0 {
		t.Fatalf("off: %+v", c)
	}
}

func TestCompileCategory(t *testing.T) {
	t.Parallel()
	r := domain.Reading{Categories: []domain.Guess{{Code: "vehicles.bicycle", P: 0.6}, {Code: "nope", P: 0.2}, {Code: "vehicles", P: 0.1}}}
	for hybrid, sure := range map[bool]float64{true: 5, false: 24} {
		c := compile(r, hybrid)
		sub, root := boosts(c, catalogdomain.BoostCategory), boosts(c, catalogdomain.BoostCategoryRoot)
		if len(root) != 1 || root[0].Code != "vehicles" || !near(root[0].Weight, sure*0.1) ||
			len(sub) != 2 || sub[0].Code != "vehicles.bicycle" || !near(sub[0].Weight, sure*0.6) || sub[1].Code != "vehicles.parts" || sub[1].Weight >= 0 {
			t.Fatalf("%+v", c.Boosts)
		}
		// A weak guess moves the page and shows nothing.
		if len(c.Chips) != 1 || c.Chips[0].ID != "category-0" || c.Chips[0].Label != "Xe đạp" || c.Chips[0].Code != "vehicles.bicycle" {
			t.Fatalf("chips %+v", c.Chips)
		}
	}
	off := compile(r.Without([]string{"category-0"}), true)
	if len(boosts(off, catalogdomain.BoostCategory)) != 0 || len(off.Chips) != 0 || len(boosts(off, catalogdomain.BoostCategoryRoot)) != 1 {
		t.Fatalf("off: %+v", off)
	}
	if r.Categories[0].P == 0 {
		t.Fatal("Without changed the reading it was given")
	}
}

func TestCompileSinksAccessories(t *testing.T) {
	t.Parallel()
	sunk := func(g ...domain.Guess) []catalogdomain.Boost {
		var out []catalogdomain.Boost
		for _, b := range compile(domain.Reading{Categories: g}, true).Boosts {
			if b.Weight < 0 {
				out = append(out, b)
			}
		}
		return out
	}
	if b := sunk(domain.Guess{Code: "phones.iphone", P: 0.7}, domain.Guess{Code: "phones", P: 0.1}); len(b) != 1 ||
		b[0].Code != "phones.accessories" || !near(b[0].Weight, -1.5*0.8) {
		t.Errorf("a device: %+v", b)
	}
	if b := sunk(domain.Guess{Code: "phones.accessories", P: 0.8}); len(b) != 0 {
		t.Errorf("an accessory: %+v", b)
	}
	if b := sunk(domain.Guess{Code: "phones.iphone", P: 0.6}, domain.Guess{Code: "phones.accessories", P: 0.3}); len(b) != 0 {
		t.Errorf("either: %+v", b)
	}
	if b := sunk(domain.Guess{Code: "phones.iphone", P: 0.3}); len(b) != 0 {
		t.Errorf("an unsure device: %+v", b)
	}
}

func TestCompilePrice(t *testing.T) {
	t.Parallel()
	for _, want := range []struct {
		lo, hi int64
		vi, en string
	}{
		{0, 3_000_000, "Dưới 3 triệu", "Under 3M ₫"},
		{1_000_000, 2_000_000, "1–2 triệu", "1–2M ₫"},
		{0, 500_000, "Dưới 500 nghìn", "Under 500K ₫"},
		{5_000_000, 0, "Từ 5 triệu", "From 5M ₫"},
		{0, 1_500_000, "Dưới 1,5 triệu", "Under 1.5M ₫"},
		{500_000, 2_000_000, "500 nghìn–2 triệu", "500K–2M ₫"},
	} {
		r := domain.Reading{PriceMin: want.lo, PriceMax: want.hi}
		for tag, label := range map[locale.Tag]string{locale.Vietnamese: want.vi, locale.English: want.en} {
			v := vocab
			v.Locale = tag
			c := domain.Compile(r, v, nil, now, true)
			p := boosts(c, catalogdomain.BoostPrice)
			if len(p) != 1 || p[0].PriceMin != want.lo || p[0].PriceMax != want.hi || !near(p[0].Weight, 8) ||
				len(c.Chips) != 1 || c.Chips[0].Label != label {
				t.Errorf("%s: %+v %+v", tag, p, c.Chips)
			}
		}
		if c := compile(r.Without([]string{"price-0"}), true); len(c.Boosts) != 0 || len(c.Chips) != 0 {
			t.Errorf("off: %+v", c)
		}
	}
}

func TestCompilePlaces(t *testing.T) {
	t.Parallel()
	r := domain.Reading{NearMe: true}
	c := compile(r, true)
	rings := boosts(c, catalogdomain.BoostNear)
	if len(rings) != 3 || rings[0].Near != origin || rings[0].RadiusKm != 2 || !near(rings[0].Weight, 1.25) ||
		rings[2].RadiusKm != 15 || len(c.Chips) != 1 || c.Chips[0].Label != "Gần bạn" || domain.RadiusBoosts(c, origin) != nil {
		t.Fatalf("near me: %+v %+v", rings, c.Chips)
	}
	if c = domain.Compile(r, vocab, nil, now, true); len(c.Boosts) != 0 || len(c.Chips) != 0 || len(domain.RadiusBoosts(c, origin)) != 3 {
		t.Fatalf("near me without an origin: %+v", c)
	}
	c = compile(domain.Reading{Place: "Hà Nội"}, true)
	if rings = boosts(c, catalogdomain.BoostNear); len(rings) != 3 || rings[0].Near != hanoi || len(c.Chips) != 1 {
		t.Fatalf("place: %+v", c)
	}
	if c = compile(domain.Reading{Place: "Atlantis"}, true); len(c.Boosts) != 0 || len(c.Chips) != 0 {
		t.Fatalf("an unknown place: %+v", c)
	}
}

func TestCompileFlags(t *testing.T) {
	t.Parallel()
	r := domain.Reading{
		Fresh: true, Offers: true, NearMe: true, Place: "Hà Nội",
		Conditions: []catalogdomain.Condition{catalogdomain.ConditionLikeNew, catalogdomain.ConditionUsed},
	}
	c := compile(r, true)
	fresh := boosts(c, catalogdomain.BoostFresh)
	if len(fresh) != 2 || !fresh[0].Since.Equal(now.Add(-72*time.Hour)) || !near(fresh[0].Weight, 1.0) || !near(fresh[1].Weight, 0.5) {
		t.Fatalf("fresh: %+v", fresh)
	}
	if o := boosts(c, catalogdomain.BoostOffers); len(o) != 1 || !near(o[0].Weight, 0.75) {
		t.Fatalf("offers: %+v", o)
	}
	cond := boosts(c, catalogdomain.BoostCondition)
	if len(cond) != 2 || cond[0].Condition != catalogdomain.ConditionLikeNew || !near(cond[0].Weight, 0.75) || !near(cond[1].Weight, 0.375) {
		t.Fatalf("condition: %+v", cond)
	}
	if got := labels(c); !slices.Equal(got, []string{"Như mới", "Đã dùng", "Hà Nội", "Gần bạn", "Mới đăng", "Cho trả giá"}) {
		t.Fatalf("labels %q", got)
	}
	off := compile(r.Without([]string{"condition-0", "place-0", "near_me-0", "fresh-0", "offers-0"}), true)
	if ids := chipIDs(off); !slices.Equal(ids, []string{"condition-1"}) || len(off.Boosts) != 1 {
		t.Fatalf("off: %+v", off)
	}
}

// Chips read in the vocabulary's language: category names from Labels,
// the rest from the catalog.
func TestCompileEnglish(t *testing.T) {
	t.Parallel()
	v := vocab
	v.Locale, v.Labels = locale.English, map[string]string{"vehicles.bicycle": "Bicycles"}
	c := domain.Compile(domain.Reading{
		Categories: []domain.Guess{{Code: "vehicles.bicycle", P: 0.5}, {Code: "sports", P: 0.4}},
		NearMe:     true, Fresh: true, Offers: true,
		Conditions: []catalogdomain.Condition{catalogdomain.ConditionNew, catalogdomain.ConditionLikeNew, catalogdomain.ConditionUsed},
	}, v, &origin, now, true)
	want := []string{"Bicycles", "Thể thao", "New", "Like new", "Used", "Near you", "Just listed", "Open to offers"}
	if got := labels(c); !slices.Equal(got, want) {
		t.Fatalf("labels %q, want %q", got, want)
	}
}

// The category leads a short query and the words a long one; a price is
// worth more than either.
func TestFuse(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]float64{"xe đạp": 1, "xe đạp trẻ em": 0.65, "tủ lạnh lg inverter 266 lít": 0.3, "a b c d e f g h": 0.3} {
		if w := (domain.Reading{Text: text}).Fuse(); w != (catalogdomain.Weights{BM25: 1, Text: 1, Boost: want}) {
			t.Errorf("%q: %+v", text, w)
		}
		if w := (domain.Reading{Text: text, PriceMax: 1}).Fuse(); !near(w.Boost, want+1.2) {
			t.Errorf("%q with a price: %+v", text, w)
		}
	}
	if domain.FusePhoto != (catalogdomain.Weights{Photo: 1}) {
		t.Error("a photo search ranks by the photo alone")
	}
}

func TestQueryKey(t *testing.T) {
	t.Parallel()
	if k := domain.QueryKey("  Xe  ĐẠP "); k != "xe đạp" {
		t.Fatalf("%q", k)
	}
}

func TestNearbyBoosts(t *testing.T) {
	t.Parallel()
	b := domain.NearbyBoosts(origin, now)
	if len(b) != 5 || b[0].Kind != catalogdomain.BoostNear || b[4].Kind != catalogdomain.BoostFresh {
		t.Fatalf("%+v", b)
	}
}
