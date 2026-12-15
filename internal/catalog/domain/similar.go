package domain

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"time"
)

// SimilarDepth is how many similar listings a listing keeps: a few pages,
// as the ranking's cost grows with its depth.
const SimilarDepth = 200

// SimilarTTL is how long a ranking of similar listings is kept; listings
// that went on sale since join at the next one.
const SimilarTTL = 6 * time.Hour

// similarRanking names the ranking SimilarTerms and FuseSimilar make; a new
// name ranks every kept list again.
const similarRanking = "similar-1"

// FuseSimilar weighs the lists of a similar-listings ranking, a starting
// value that search-eval tunes (see the docs, architecture/search-and-discovery).
var FuseSimilar = Weights{BM25: 0.5, Text: 1, Photo: 1, Boost: 0.5}

// SimilarPriceBand is the share of the source's price either side of it
// that a similar listing's price is boosted within.
const SimilarPriceBand = 0.3

// SimilarSource is what a similar-listings ranking reads of its source: its
// title, category and price, the hash of its embedded text and the photos
// with a vector, under the model versions and cosine floors.
type SimilarSource struct {
	Title, Category           string
	Price                     int64
	TextHash                  []byte
	Photos                    []string
	TextVersion, PhotoVersion string
	TextMin, PhotoMin         float64
}

// Basis fingerprints s and the ranking: a kept list whose basis differs
// was ranked from another source or by another ranking.
func (s SimilarSource) Basis() []byte {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%q %q %q %d %x %q %q %g %g %q", similarRanking, s.Title, s.Category, s.Price, s.TextHash,
		s.TextVersion, s.PhotoVersion, s.TextMin, s.PhotoMin, slices.Sorted(slices.Values(s.Photos)))
	return h.Sum(nil)
}

// Terms are the BM25 terms of the ranking: the title as a phrase, and
// boosts for the subcategory and for prices within SimilarPriceBand of the
// source's. The title is a seller's, not typed in a hurry, so it matches
// without one-edit typos: those matched most of the catalog and tripled the
// ranking's time.
func (s SimilarSource) Terms() ([]Phrase, []Boost) {
	band := int64(float64(s.Price) * SimilarPriceBand)
	return []Phrase{{Text: s.Title, Weight: 1, Exact: true}},
		[]Boost{
			{Kind: BoostCategory, Code: s.Category, Weight: 1.5},
			{Kind: BoostPrice, PriceMin: s.Price - band, PriceMax: s.Price + band, Weight: 1.5},
		}
}
