package repository

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/shopnexus/server/internal/catalog/domain"
)

// SearchTTL is how long a process keeps the hits of a word search everyone
// would get alike; a listing put on sale since shows after it.
const SearchTTL = time.Minute

// SearchCacheSize is how many searches a process keeps at most.
const SearchCacheSize = 10_000

type cachedHits struct {
	hits []domain.Hit
	at   time.Time
}

type cachedSearches struct {
	Searches

	now   func() time.Time
	mu    sync.Mutex
	kept  map[string]cachedHits
	reads singleflight.Group
}

// CacheSearches keeps for SearchTTL the hits of the word searches that are
// the same for everyone: no viewer's exclusions, no query vectors, no list
// of IDs and no point in the SQL (a radius or the nearest sort). The
// searches that miss together share one read. Other searches and Words go
// to inner.
func CacheSearches(inner Searches, now func() time.Time) Searches {
	return &cachedSearches{Searches: inner, now: now, kept: map[string]cachedHits{}}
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
	now := c.now()
	c.mu.Lock()
	hit, found := c.kept[key]
	c.mu.Unlock()
	if found && now.Sub(hit.at) < SearchTTL {
		return slices.Clone(hit.hits), nil
	}
	read := c.reads.DoChan(key, func() (any, error) {
		// A cancelled request must not fail the others waiting on this read.
		hits, err := c.Searches.Search(context.WithoutCancel(ctx), s)
		if err != nil {
			return nil, fmt.Errorf("search: %w", err)
		}
		c.keep(key, hits)
		return hits, nil
	})
	select {
	case r := <-read:
		if r.Err != nil {
			return nil, r.Err
		}
		hits, isHits := r.Val.([]domain.Hit)
		if !isHits {
			return nil, fmt.Errorf("the shared search returned %T", r.Val)
		}
		return slices.Clone(hits), nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for the search: %w", context.Cause(ctx))
	}
}

// keep stores hits under key. A full cache first drops what expired, then,
// still full, a tenth of what it holds.
func (c *cachedSearches) keep(key string, hits []domain.Hit) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.kept) >= SearchCacheSize {
		for k, v := range c.kept {
			if now.Sub(v.at) >= SearchTTL {
				delete(c.kept, k)
			}
		}
		for k := range c.kept {
			if len(c.kept) < SearchCacheSize*9/10 {
				break
			}
			delete(c.kept, k)
		}
	}
	c.kept[key] = cachedHits{hits: hits, at: now}
}
