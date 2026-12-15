package repository

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/platform/cache"
)

// SearchTTL is how long a process keeps the hits of a word search everyone
// would get alike; a listing put on sale since shows after it.
const SearchTTL = time.Minute

// SearchCacheSize is how many searches a process keeps at most.
const SearchCacheSize = 10_000

type cachedSearches struct {
	Searches

	kept *cache.Map[[]domain.Hit]
}

// CacheSearches keeps for SearchTTL the hits of the word searches that are
// the same for everyone: no viewer's exclusions, no query vectors, no list
// of IDs and no point in the SQL (a radius or the nearest sort). The
// searches that miss together share one read. Other searches and Words go
// to inner.
func CacheSearches(inner Searches, now func() time.Time) Searches {
	return &cachedSearches{Searches: inner, kept: cache.New[[]domain.Hit](SearchTTL, SearchCacheSize, now)}
}

// searchKey is the key of a search the cache keeps, false for one it does
// not. The origin is left out: without a radius or the nearest sort only
// the cards read it.
func searchKey(s domain.Search) (string, bool) {
	if len(s.Phrases) == 0 || len(s.ExcludeListings) > 0 || len(s.ExcludeSellers) > 0 ||
		s.Vectors.Text != nil || s.Vectors.Photo != nil || len(s.Filters.IDs) > 0 ||
		s.Filters.RadiusKm > 0 || s.Sort == domain.SortNearest || s.Sort == domain.SortBlend {
		return "", false
	}
	s.Filters.Origin = nil
	return fmt.Sprintf("%+v", s), true
}

func (c *cachedSearches) Search(ctx context.Context, s domain.Search) ([]domain.Hit, error) {
	key, ok := searchKey(s)
	if !ok {
		return c.Searches.Search(ctx, s) //nolint:wrapcheck // the search's own error, passed through
	}
	hits, err := c.kept.Load(ctx, key, func(ctx context.Context) ([]domain.Hit, error) {
		read, err := c.Searches.Search(ctx, s)
		if err != nil {
			return nil, fmt.Errorf("search: %w", err)
		}
		return read, nil
	})
	if err != nil {
		return nil, fmt.Errorf("load the search: %w", err)
	}
	return slices.Clone(hits), nil
}
