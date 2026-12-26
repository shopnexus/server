package domain

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/platform/locale"
	"github.com/shopnexus/server/internal/platform/textkey"
)

const (
	// ModelTimeout bounds a search's embedding, which the search waits for.
	ModelTimeout = 4 * time.Second
	// VectorKeepUnused is how long a text's vector stays after its write when
	// no search reads it again, VectorKeepUsed after its last read when one
	// did; past VectorCacheMax rows the least used go first. A read counts
	// once per VectorTouchEvery, so most reads write nothing.
	VectorKeepUnused = 30 * 24 * time.Hour
	VectorKeepUsed   = 180 * 24 * time.Hour
	VectorCacheMax   = 2_000_000
	VectorTouchEvery = 24 * time.Hour
)

// Attr is what a part of a reading is about.
type Attr string

const (
	AttrPhrase    Attr = "phrase"
	AttrCategory  Attr = "category"
	AttrPrice     Attr = "price"
	AttrCondition Attr = "condition"
	AttrPlace     Attr = "place"
	AttrNearMe    Attr = "near_me"
	AttrFresh     Attr = "fresh"
	AttrOffers    Attr = "offers"
)

// id is the chip of an attribute's nth value.
func (a Attr) id(n int) string { return fmt.Sprintf("%s-%d", a, n) }

// Vocabulary resolves what the reader named against real rows, and says the
// chips in a language.
type Vocabulary struct {
	// Categories maps each code, roots and subcategories, to its Vietnamese
	// name, the one the search history keeps.
	Categories map[string]string
	// Labels maps codes to the names chips show in Locale; a code it lacks
	// shows its Vietnamese name.
	Labels map[string]string
	// Locale is the language of the chips; empty reads as the default.
	Locale locale.Tag
	// Places are the points of the place names in the reading; a name with
	// no single place is missing.
	Places map[string]catalogdomain.Point
}

// Chip is a part of a reading shown to the person, who may turn it off by
// its ID.
type Chip struct {
	ID    string `json:"id"`
	Kind  Attr   `json:"kind"`
	Label string `json:"label"`
	// Code is a category chip's category code, which the search history
	// keeps; the API leaves it out.
	Code string `json:"-"`
}

// Compiled is a reading resolved into catalog's search terms.
type Compiled struct {
	Phrases []catalogdomain.Phrase
	Boosts  []catalogdomain.Boost
	Chips   []Chip
}

// scale is what a sure category, an accessory of the device asked for and a
// price in range move a listing by.
type scale struct{ category, accessory, price float64 }

var (
	// fused weighs the boost list of a hybrid search, where only the order
	// it gives counts, and worded a search on BM25 alone, whose points the
	// boosts add to. Both were chosen on graded queries (reader/tools).
	fused  = scale{category: 5, accessory: -1.5, price: 8}
	worded = scale{category: 24, accessory: -8, price: 8}
)

const (
	// typedWeight is what the words as typed count beside the corrected ones.
	typedWeight     = 0.5
	conditionWeight = 0.75
	offersWeight    = 0.75
	freshWeight     = 1.0
	// chipFrom is how sure the reader is of a category it shows.
	chipFrom = 0.3
	// Someone wants the device when its categories reach deviceFrom and its
	// accessories stay under accessoryUnder.
	deviceFrom     = 0.4
	accessoryUnder = 0.15
)

// position is how much the 1st, 2nd and 3rd condition count.
var position = []float64{1, 0.5, 0.33}

// accessories are the subcategories of a root's accessories and parts.
// Their titles list every model they fit, so on words they outrank it.
var accessories = []string{"phones.accessories", "laptop.parts", "camera.accessories", "vehicles.parts"}

// rings are the distance boosts around a point.
var rings = []struct{ km, weight float64 }{{2, 1.25}, {5, 0.75}, {15, 0.4}}

// freshness are the age boosts, each a share of the fresh weight.
var freshness = []struct {
	age   time.Duration
	share float64
}{{3 * 24 * time.Hour, 1}, {7 * 24 * time.Hour, 0.5}}

// Without is r without the parts whose chips are in off. The others keep
// their chip IDs.
func (r Reading) Without(off []string) Reading {
	is := func(a Attr, n int) bool { return slices.Contains(off, a.id(n)) }
	if is(AttrPhrase, 0) {
		r.Text = r.Typed
	}
	r.Categories = slices.Clone(r.Categories)
	for i := range r.Categories {
		if is(AttrCategory, i) {
			r.Categories[i].P = 0
		}
	}
	r.Conditions = slices.Clone(r.Conditions)
	for i := range r.Conditions {
		if is(AttrCondition, i) {
			r.Conditions[i] = ""
		}
	}
	if is(AttrPrice, 0) {
		r.PriceMin, r.PriceMax = 0, 0
	}
	if is(AttrPlace, 0) {
		r.Place = ""
	}
	r.NearMe = r.NearMe && !is(AttrNearMe, 0)
	r.Fresh = r.Fresh && !is(AttrFresh, 0)
	r.Offers = r.Offers && !is(AttrOffers, 0)
	return r
}

// Phrases are the words r searches: the corrected ones, and the typed ones
// for less when they differ. Titles match them with diacritics folded away.
func (r Reading) Phrases() []catalogdomain.Phrase {
	out := []catalogdomain.Phrase{{Text: r.Text, Weight: 1, Folded: true}}
	if !strings.EqualFold(r.Text, r.Typed) {
		out = append(out, catalogdomain.Phrase{Text: r.Typed, Weight: typedWeight, Folded: true})
	}
	return out
}

// Compile resolves r into phrases, boosts and chips. What does not resolve
// is dropped: a page missing one part is still worth serving. origin is
// where the person searches from, nil when they gave no position; hybrid
// says a text vector joins the words.
func Compile(r Reading, v Vocabulary, origin *catalogdomain.Point, now time.Time, hybrid bool) Compiled {
	c := Compiled{Phrases: r.Phrases()}
	say := writer{locale.Of(string(v.Locale))}
	w := worded
	if hybrid {
		w = fused
	}
	add := func(a Attr, n int, label string, boosts ...catalogdomain.Boost) {
		c.Boosts = append(c.Boosts, boosts...)
		c.Chips = append(c.Chips, Chip{ID: a.id(n), Kind: a, Label: label})
	}
	if textkey.Fold(r.Text) != textkey.Fold(r.Typed) {
		add(AttrPhrase, 0, r.Text)
	}
	c.categories(r.Categories, v, w)
	if r.PriceMin > 0 || r.PriceMax > 0 {
		add(AttrPrice, 0, say.price(r.PriceMin, r.PriceMax), catalogdomain.Boost{
			Kind: catalogdomain.BoostPrice, PriceMin: r.PriceMin, PriceMax: r.PriceMax, Weight: w.price,
		})
	}
	for i, cond := range r.Conditions[:min(len(r.Conditions), len(position))] {
		if label, ok := say.condition(cond); ok {
			add(AttrCondition, i, label, catalogdomain.Boost{
				Kind: catalogdomain.BoostCondition, Condition: cond, Weight: conditionWeight * position[i],
			})
		}
	}
	if p, ok := v.Places[r.Place]; ok {
		add(AttrPlace, 0, r.Place, ringsAround(p, 1)...)
	}
	if r.NearMe && origin != nil {
		add(AttrNearMe, 0, say.say("chip.near_me"), ringsAround(*origin, 1)...)
	}
	if r.Fresh {
		add(AttrFresh, 0, say.say("chip.fresh"), freshBoosts(now, 1)...)
	}
	if r.Offers {
		add(AttrOffers, 0, say.say("chip.offers"), catalogdomain.Boost{Kind: catalogdomain.BoostOffers, Weight: offersWeight})
	}
	return c
}

// categories boosts each guess by how sure it is, shows the surer ones, and
// sinks the accessories of a device the guesses name.
func (c *Compiled) categories(guesses []Guess, v Vocabulary, w scale) {
	sure, roots := map[string]float64{}, map[string]float64{}
	for i, g := range guesses {
		name, ok := v.Categories[g.Code]
		if !ok || g.P == 0 {
			continue
		}
		root, _, sub := strings.Cut(g.Code, ".")
		kind := catalogdomain.BoostCategoryRoot
		if sub {
			kind = catalogdomain.BoostCategory
		}
		sure[g.Code] = g.P
		if !slices.Contains(accessories, g.Code) {
			roots[root] += g.P
		}
		c.Boosts = append(c.Boosts, catalogdomain.Boost{Kind: kind, Code: g.Code, Weight: w.category * g.P})
		if g.P < chipFrom {
			continue
		}
		if label, ok := v.Labels[g.Code]; ok {
			name = label
		}
		c.Chips = append(c.Chips, Chip{ID: AttrCategory.id(i), Kind: AttrCategory, Label: name, Code: g.Code})
	}
	for _, code := range accessories {
		root, _, _ := strings.Cut(code, ".")
		if roots[root] >= deviceFrom && sure[code] < accessoryUnder {
			c.Boosts = append(c.Boosts, catalogdomain.Boost{Kind: catalogdomain.BoostCategory, Code: code, Weight: w.accessory * roots[root]})
		}
	}
}

// Fuse is the weights of r's hybrid search. A short query is a wish for a
// kind of item, so its category leads; the more words it has, the more the
// words themselves say. A price is worth more than either.
func (r Reading) Fuse() catalogdomain.Weights {
	const short, long = 2, 6 // words
	specific := min(1, max(0, float64(len(strings.Fields(r.Text))-short)/(long-short)))
	boost := 1 - 0.7*specific
	if r.PriceMin > 0 || r.PriceMax > 0 {
		boost += 1.2
	}
	return catalogdomain.Weights{BM25: 1, Text: 1, Boost: math.Round(boost*1000) / 1000}
}

// RadiusBoosts lean a worded search with a radius towards the closer
// listings, at half the rings so the words still lead. None when c already
// scores a distance.
func RadiusBoosts(c Compiled, origin catalogdomain.Point) []catalogdomain.Boost {
	if slices.ContainsFunc(c.Boosts, func(b catalogdomain.Boost) bool { return b.Kind == catalogdomain.BoostNear }) {
		return nil
	}
	return ringsAround(origin, 0.5)
}

func ringsAround(p catalogdomain.Point, scale float64) []catalogdomain.Boost {
	out := make([]catalogdomain.Boost, 0, len(rings))
	for _, r := range rings {
		out = append(out, catalogdomain.Boost{Kind: catalogdomain.BoostNear, Near: p, RadiusKm: r.km, Weight: scale * r.weight})
	}
	return out
}

func freshBoosts(now time.Time, scale float64) []catalogdomain.Boost {
	out := make([]catalogdomain.Boost, 0, len(freshness))
	for _, f := range freshness {
		out = append(out, catalogdomain.Boost{
			Kind: catalogdomain.BoostFresh, Since: now.Add(-f.age), Weight: scale * f.share * freshWeight,
		})
	}
	return out
}

// NearbyBoosts are the nearby feed's whole score: the distance rings around
// origin and the freshness boosts.
func NearbyBoosts(origin catalogdomain.Point, now time.Time) []catalogdomain.Boost {
	return append(ringsAround(origin, 1), freshBoosts(now, 1)...)
}
