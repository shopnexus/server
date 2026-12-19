package domain

import catalogdomain "github.com/shopnexus/server/internal/catalog/domain"

// The weights of each list in a hybrid search's RRF, starting values that
// make search-eval tunes (see the docs, architecture/search-and-discovery).
// Boost is high because RRF fuses ranks: below it a price chip barely moved
// a page the price-blind vector lists ranked.
// Similar listings rank in catalog, by catalogdomain.FuseSimilar.
var (
	FuseQuery = catalogdomain.Weights{BM25: 1, Text: 1, Photo: 0.5, Boost: 2.5}
	FusePhoto = catalogdomain.Weights{Photo: 1}
)
