package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/catalog/repository"
)

type countingSearches struct {
	repository.Searches

	runs int
	fail error
}

func (c *countingSearches) Search(_ context.Context, s domain.Search) ([]domain.Hit, error) {
	c.runs++
	if c.fail != nil {
		return nil, c.fail
	}
	return []domain.Hit{{ID: uuid.NewV7(), Point: domain.Point{Lat: float64(s.Offset)}}}, nil
}

func TestCacheSearches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	inner := &countingSearches{}
	cache := repository.CacheSearches(inner, func() time.Time { return clock })
	hn := domain.Point{Lat: 21.03, Lng: 105.85}
	words := domain.Search{Phrases: []domain.Phrase{{Text: "xe đạp", Weight: 1, Folded: true}}, Sort: domain.SortRelevance, Limit: 21}
	run := func(s domain.Search) []domain.Hit {
		t.Helper()
		hits, err := cache.Search(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		return hits
	}

	first := run(words)
	fromHere := words
	fromHere.Filters.Origin = &hn
	if again := run(fromHere); again[0].ID != first[0].ID || inner.runs != 1 {
		t.Fatalf("the same words from a position without a radius are kept: %d runs", inner.runs)
	}
	next := words
	next.Offset = 20
	run(next)
	if inner.runs != 2 {
		t.Fatalf("another page is its own search: %d runs", inner.runs)
	}

	for name, change := range map[string]func(*domain.Search){
		"no words":  func(s *domain.Search) { s.Phrases = nil },
		"exclusion": func(s *domain.Search) { s.ExcludeSellers = []uuid.UUID{uuid.NewV7()} },
		"vectors":   func(s *domain.Search) { s.Vectors.Text = []float32{1} },
		"ids":       func(s *domain.Search) { s.Filters.IDs = []uuid.UUID{uuid.NewV7()} },
		"radius":    func(s *domain.Search) { s.Filters.Origin, s.Filters.RadiusKm = &hn, 10 },
		"nearest":   func(s *domain.Search) { s.Filters.Origin, s.Sort = &hn, domain.SortNearest },
	} {
		s := words
		change(&s)
		before := inner.runs
		run(s)
		run(s)
		if inner.runs != before+2 {
			t.Errorf("%s: a search not kept ran %d times, want 2", name, inner.runs-before)
		}
	}

	runs := inner.runs
	clock = clock.Add(repository.SearchTTL)
	if again := run(words); again[0].ID == first[0].ID || inner.runs != runs+1 {
		t.Fatalf("after the TTL the search runs again: %d runs", inner.runs-runs)
	}

	clock = clock.Add(repository.SearchTTL)
	inner.fail = errors.New("db down")
	if _, err := cache.Search(ctx, words); err == nil {
		t.Fatal("a failed search returned no error")
	}
	inner.fail = nil
	run(words)
	if inner.runs != runs+3 {
		t.Fatalf("a failure is not kept: %d runs, want %d", inner.runs, runs+3)
	}
}
