package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/shopnexus/server/internal/platform/cache"
)

// RegionTTL is how long a process keeps a commune's place. Only migrations
// change the communes, so an hour bounds how long a process that outlives
// one shows the old name.
const RegionTTL = time.Hour

// RegionCacheSize is above the number of communes, so every one stays.
const RegionCacheSize = 10_000

type cachedRegions struct {
	Regions

	places *cache.Map[Place]
}

// CacheRegions keeps each commune Places read for RegionTTL and reads only
// the codes it lacks; an unknown code is read again each time. The other
// reads go to inner.
func CacheRegions(inner Regions, now func() time.Time) Regions {
	return &cachedRegions{Regions: inner, places: cache.New[Place](RegionTTL, RegionCacheSize, now)}
}

func (c *cachedRegions) Places(ctx context.Context, codes []string) ([]Place, error) {
	out := make([]Place, 0, len(codes))
	var missing []string
	for _, code := range codes {
		if p, ok := c.places.Get(code); ok {
			out = append(out, p)
		} else {
			missing = append(missing, code)
		}
	}
	if len(missing) == 0 {
		return out, nil
	}
	read, err := c.Regions.Places(ctx, missing)
	if err != nil {
		return nil, fmt.Errorf("read the communes: %w", err)
	}
	for _, p := range read {
		c.places.Put(p.Code, p)
	}
	return append(out, read...), nil
}
