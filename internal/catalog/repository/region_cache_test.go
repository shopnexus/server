package repository_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/shopnexus/server/internal/catalog/repository"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

type countingRegions struct {
	repository.Regions

	asked [][]string
}

func (c *countingRegions) Places(ctx context.Context, codes []string) ([]repository.Place, error) {
	c.asked = append(c.asked, slices.Clone(codes))
	return c.Regions.Places(ctx, codes)
}

func TestCacheRegions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	inner := &countingRegions{Regions: repository.NewRegions(pgtest.New(t))}
	cache := repository.CacheRegions(inner, func() time.Time { return clock })
	codes := func(ps []repository.Place) []string {
		out := make([]string, 0, len(ps))
		for _, p := range ps {
			out = append(out, p.Code)
		}
		slices.Sort(out)
		return out
	}

	first, err := cache.Places(ctx, []string{"00004", "26704"})
	if err != nil || !slices.Equal(codes(first), []string{"00004", "26704"}) || first[0].Province == "" {
		t.Fatalf("Places = %v, %v", first, err)
	}
	again, err := cache.Places(ctx, []string{"00004", "26704", "00008", "nope"})
	if err != nil || !slices.Equal(codes(again), []string{"00004", "00008", "26704"}) {
		t.Fatalf("Places = %v, %v", again, err)
	}
	if want := [][]string{{"00004", "26704"}, {"00008", "nope"}}; !slices.EqualFunc(inner.asked, want, slices.Equal) {
		t.Fatalf("store asked for %v, want only the codes it lacked: %v", inner.asked, want)
	}

	clock = clock.Add(repository.RegionTTL)
	if _, err = cache.Places(ctx, []string{"00004"}); err != nil || len(inner.asked) != 3 {
		t.Fatalf("a commune past the TTL was not read again: %v, %v", inner.asked, err)
	}
}
