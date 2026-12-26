package domain

import (
	"strings"

	catalogdomain "github.com/shopnexus/server/internal/catalog/domain"
)

// Reading is what the reader finds in a query. It is a guess that moves
// listings up and down, never a filter.
type Reading struct {
	// Typed are the words left once the price, place and the like are read
	// out, as the person wrote them.
	Typed string
	// Text is Typed with its typos fixed, its diacritics put back and its
	// English item names in Vietnamese.
	Text string
	// Categories are the likely categories, likeliest first.
	Categories []Guess
	// PriceMin and PriceMax are in đồng, 0 for an open end.
	PriceMin, PriceMax int64
	Conditions         []catalogdomain.Condition
	// Place is a province's name without its kind, empty for none.
	Place                 string
	NearMe, Fresh, Offers bool
}

// Guess is a category with how sure the reader is of it, 0 to 1.
type Guess struct {
	Code string
	P    float64
}

// QueryKey is a query as the vector cache keys it: lowercase, whitespace
// collapsed.
func QueryKey(q string) string { return strings.ToLower(strings.Join(strings.Fields(q), " ")) }
