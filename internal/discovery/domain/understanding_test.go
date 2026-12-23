package domain_test

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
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
		Categories: map[string]string{"vehicles": "Xe cộ", "vehicles.bicycle": "Xe đạp", "sports": "Thể thao"},
		Places:     map[string]catalogdomain.Point{"Hà Nội": hanoi},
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

func TestCompileNothing(t *testing.T) {
	t.Parallel()
	c := domain.Compile(domain.Understanding{}, "xe dap", vocab, nil, now, nil)
	if len(c.Phrases) != 1 || c.Phrases[0].Text != "xe dap" || !near(c.Phrases[0].Weight, domain.RawWeight) ||
		len(c.Boosts) != 0 || len(c.Chips) != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestCompileCategory(t *testing.T) {
	t.Parallel()
	u := domain.Understanding{Boosts: []domain.Signal{{Attr: domain.AttrCategory, Values: []string{"vehicles.bicycle", "nope", "vehicles"}}}}
	c := domain.Compile(u, "xe", vocab, nil, now, nil)
	sub, root := boosts(c, catalogdomain.BoostCategory), boosts(c, catalogdomain.BoostCategoryRoot)
	if len(sub) != 1 || sub[0].Code != "vehicles.bicycle" || !near(sub[0].Weight, 1.5) ||
		len(root) != 1 || root[0].Code != "vehicles" || !near(root[0].Weight, 1.5*0.33) {
		t.Fatalf("%+v", c.Boosts)
	}
	if ids := chipIDs(c); !slices.Equal(ids, []string{"category-0", "category-2"}) || c.Chips[0].Label != "Xe đạp" ||
		c.Chips[0].Code != "vehicles.bicycle" || c.Chips[1].Code != "vehicles" {
		t.Fatalf("chips %+v", c.Chips)
	}
	off := domain.Compile(u, "xe", vocab, nil, now, []string{"category-0"})
	if len(boosts(off, catalogdomain.BoostCategory)) != 0 || slices.Contains(chipIDs(off), "category-0") {
		t.Fatalf("off: %+v", off)
	}
}

func TestCompilePrice(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]struct {
		lo, hi int64
		vi, en string
	}{
		"-3000000":        {0, 3_000_000, "Dưới 3 triệu", "Under 3M ₫"},
		"1000000-2000000": {1_000_000, 2_000_000, "1–2 triệu", "1–2M ₫"},
		"-500000":         {0, 500_000, "Dưới 500 nghìn", "Under 500K ₫"},
		"5000000-":        {5_000_000, 0, "Từ 5 triệu", "From 5M ₫"},
		"-1500000":        {0, 1_500_000, "Dưới 1,5 triệu", "Under 1.5M ₫"},
		"500000-2000000":  {500_000, 2_000_000, "500 nghìn–2 triệu", "500K–2M ₫"},
	} {
		u := domain.Understanding{Boosts: []domain.Signal{{Attr: domain.AttrPrice, Values: []string{value}}}}
		for tag, label := range map[locale.Tag]string{locale.Vietnamese: want.vi, locale.English: want.en} {
			v := vocab
			v.Locale = tag
			c := domain.Compile(u, "x", v, nil, now, nil)
			p := boosts(c, catalogdomain.BoostPrice)
			if len(p) != 1 || p[0].PriceMin != want.lo || p[0].PriceMax != want.hi || !near(p[0].Weight, 3) ||
				len(c.Chips) != 1 || c.Chips[0].Label != label {
				t.Errorf("%s %s: %+v %+v", value, tag, p, c.Chips)
			}
		}
	}
	for _, bad := range []string{"abc", "-", "3-1", "-x"} {
		u := domain.Understanding{Boosts: []domain.Signal{{Attr: domain.AttrPrice, Values: []string{bad}}}}
		if c := domain.Compile(u, "x", vocab, nil, now, nil); len(c.Boosts) != 0 {
			t.Errorf("%q: %+v", bad, c.Boosts)
		}
	}
}

func TestCompilePlaces(t *testing.T) {
	t.Parallel()
	nearMe := domain.Understanding{Boosts: []domain.Signal{{Attr: domain.AttrNearMe}}}
	c := domain.Compile(nearMe, "x", vocab, &origin, now, nil)
	rings := boosts(c, catalogdomain.BoostNear)
	if len(rings) != 3 || rings[0].Near != origin || rings[0].RadiusKm != 2 || !near(rings[0].Weight, 1.25) ||
		rings[2].RadiusKm != 15 || len(c.Chips) != 1 || c.Chips[0].Label != "Gần bạn" {
		t.Fatalf("near me: %+v %+v", rings, c.Chips)
	}
	if c = domain.Compile(nearMe, "x", vocab, nil, now, nil); len(c.Boosts) != 0 {
		t.Fatalf("near me without an origin: %+v", c.Boosts)
	}
	place := domain.Understanding{Boosts: []domain.Signal{{Attr: domain.AttrPlace, Values: []string{"Hà Nội", "Atlantis"}}}}
	c = domain.Compile(place, "x", vocab, nil, now, nil)
	if rings = boosts(c, catalogdomain.BoostNear); len(rings) != 3 || rings[0].Near != hanoi || len(c.Chips) != 1 {
		t.Fatalf("place: %+v", c)
	}
}

func TestCompileFlags(t *testing.T) {
	t.Parallel()
	u := domain.Understanding{Boosts: []domain.Signal{
		{Attr: domain.AttrFresh}, {Attr: domain.AttrOffers}, {Attr: domain.AttrCondition, Values: []string{"like_new", "broken"}},
	}}
	c := domain.Compile(u, "x", vocab, nil, now, nil)
	fresh := boosts(c, catalogdomain.BoostFresh)
	if len(fresh) != 2 || !fresh[0].Since.Equal(now.Add(-72*time.Hour)) || !near(fresh[0].Weight, 1.0) || !near(fresh[1].Weight, 0.5) {
		t.Fatalf("fresh: %+v", fresh)
	}
	if o := boosts(c, catalogdomain.BoostOffers); len(o) != 1 || !near(o[0].Weight, 0.75) {
		t.Fatalf("offers: %+v", o)
	}
	if cond := boosts(c, catalogdomain.BoostCondition); len(cond) != 1 || cond[0].Condition != catalogdomain.ConditionLikeNew {
		t.Fatalf("condition: %+v", cond)
	}
	if got := labels(c); !slices.Equal(got, []string{"Mới đăng", "Cho trả giá", "Như mới"}) {
		t.Fatalf("labels %q", got)
	}
}

// Chips read in the vocabulary's language: category names from Labels,
// the rest from the catalog. Twins still compare the Vietnamese names.
func TestCompileEnglish(t *testing.T) {
	t.Parallel()
	v := vocab
	v.Locale, v.Labels = locale.English, map[string]string{"vehicles.bicycle": "Bicycles"}
	u := domain.Understanding{Boosts: []domain.Signal{
		{Attr: domain.AttrCategory, Values: []string{"vehicles.bicycle", "sports"}},
		{Attr: domain.AttrPhrase, Values: []string{"xe đạp"}},
		{Attr: domain.AttrNearMe},
		{Attr: domain.AttrFresh},
		{Attr: domain.AttrOffers},
		{Attr: domain.AttrCondition, Values: []string{"new", "like_new", "used"}},
	}}
	c := domain.Compile(u, "x", v, &origin, now, nil)
	want := []string{"Bicycles", "Thể thao", "Near you", "Just listed", "Open to offers", "New", "Like new", "Used"}
	if got := labels(c); !slices.Equal(got, want) {
		t.Fatalf("labels %q, want %q", got, want)
	}
	if c.Chips[0].Code != "vehicles.bicycle" {
		t.Fatalf("%+v", c.Chips[0])
	}
}

func labels(c domain.Compiled) []string {
	out := make([]string, 0, len(c.Chips))
	for _, ch := range c.Chips {
		out = append(out, ch.Label)
	}
	return out
}

func TestCompileDemote(t *testing.T) {
	t.Parallel()
	u := domain.Understanding{Demotes: []domain.Signal{{Attr: domain.AttrCategory, Values: []string{"sports"}}}}
	c := domain.Compile(u, "x", vocab, nil, now, nil)
	if root := boosts(c, catalogdomain.BoostCategoryRoot); len(root) != 1 || !near(root[0].Weight, -1.5) || len(c.Chips) != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestCompileTwinChips(t *testing.T) {
	t.Parallel()
	u := domain.Understanding{Boosts: []domain.Signal{
		{Attr: domain.AttrCategory, Values: []string{"vehicles.bicycle"}},
		{Attr: domain.AttrPhrase, Values: []string{"xe ĐẠP"}},
	}}
	c := domain.Compile(u, "xe dap", vocab, nil, now, nil)
	if ids := chipIDs(c); !slices.Equal(ids, []string{"category-0"}) || len(boosts(c, catalogdomain.BoostCategory)) != 1 ||
		!slices.ContainsFunc(c.Phrases, func(p catalogdomain.Phrase) bool { return p.Text == "xe ĐẠP" }) {
		t.Fatalf("one chip, both terms: %+v", c)
	}
	off := domain.Compile(u, "xe dap", vocab, nil, now, []string{"category-0"})
	if len(off.Chips) != 0 || len(off.Boosts) != 0 || slices.ContainsFunc(off.Phrases, func(p catalogdomain.Phrase) bool { return p.Text == "xe ĐẠP" }) {
		t.Fatalf("off drops both: %+v", off)
	}
}

func TestCompilePhrases(t *testing.T) {
	t.Parallel()
	u := domain.Understanding{Boosts: []domain.Signal{{Attr: domain.AttrPhrase, Values: []string{"xe đạp touring", "xe đạp"}}}}
	c := domain.Compile(u, "xe dap touring", vocab, nil, now, nil)
	if len(c.Phrases) != 3 || !near(c.Phrases[0].Weight, 1) || !near(c.Phrases[1].Weight, 0.5) ||
		c.Phrases[2].Text != "xe dap touring" || !near(c.Phrases[2].Weight, domain.RawWeight) {
		t.Fatalf("%+v", c.Phrases)
	}
	same := domain.Compile(u, "  Xe ĐẠP  ", vocab, nil, now, nil)
	if len(same.Phrases) != 2 {
		t.Fatalf("the raw query the model named is not added again: %+v", same.Phrases)
	}
}

func TestCompileDropsWhatItCannotRead(t *testing.T) {
	t.Parallel()
	u := domain.Understanding{Boosts: []domain.Signal{
		{Attr: "colour", Values: []string{"red"}},
		{Attr: domain.AttrPhrase, Values: []string{"", " ", "a", "b", "c", "d"}},
	}}
	c := domain.Compile(u, "q", vocab, nil, now, nil)
	if len(c.Phrases) != 2 || c.Phrases[0].Text != "a" || len(c.Boosts) != 0 {
		t.Fatalf("only the first three values count, empty ones drop: %+v", c)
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

func TestSchemaIsJSON(t *testing.T) {
	t.Parallel()
	var v map[string]any
	if err := json.Unmarshal(domain.Schema(), &v); err != nil || v["type"] != "object" {
		t.Fatalf("%v %v", v, err)
	}
}

func TestPlaceNames(t *testing.T) {
	t.Parallel()
	u := domain.Understanding{
		Boosts: []domain.Signal{
			{Attr: domain.AttrPlace, Values: []string{" Hà Nội ", "", "Huế", "Đà Nẵng"}},
			{Attr: domain.AttrPhrase, Values: []string{"xe đạp"}},
		},
		Demotes: []domain.Signal{{Attr: domain.AttrPlace, Values: []string{"Cần Thơ"}}},
	}
	if got := domain.PlaceNames(u); !slices.Equal(got, []string{"Hà Nội", "Huế", "Cần Thơ"}) {
		t.Fatalf("%q", got)
	}
}

func TestSchemaAsksForRewriteAndVisual(t *testing.T) {
	t.Parallel()
	var s struct {
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(domain.Schema(), &s); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(s.Required, "rewritten") || !slices.Contains(s.Required, "visual") ||
		s.Properties["visual"] == nil || domain.PromptVersion != 4 {
		t.Fatalf("%+v v%d", s.Required, domain.PromptVersion)
	}
	if p := domain.SystemPrompt(nil, time.Now()); !strings.Contains(p, "rewritten") || !strings.Contains(p, "visual") {
		t.Fatal("the prompt does not explain the new fields")
	}
}

func TestCompileNearMeWords(t *testing.T) {
	t.Parallel()
	origin := &catalogdomain.Point{Lat: 21.03, Lng: 105.85}
	for raw, want := range map[string]string{
		"iphone gần tôi": "iphone", "iphone gan toi": "iphone", "xe đạp gần đây giá rẻ": "xe đạp giá rẻ", "gần tôi": "",
	} {
		c := domain.Compile(domain.Understanding{}, raw, domain.Vocabulary{}, origin, time.Now(), nil)
		got := ""
		if len(c.Phrases) > 0 {
			got = c.Phrases[0].Text
		}
		if got != want || len(boosts(c, catalogdomain.BoostNear)) != 3 || domain.RadiusBoosts(c, *origin) != nil {
			t.Errorf("%q: %+v", raw, c)
		}
	}
	c := domain.Compile(domain.Understanding{}, "thuốc bổ gan", domain.Vocabulary{}, origin, time.Now(), nil)
	if c.Phrases[0].Text != "thuốc bổ gan" || len(c.Boosts) != 0 || len(domain.RadiusBoosts(c, *origin)) != 3 {
		t.Errorf("no near words: %+v", c)
	}
}
