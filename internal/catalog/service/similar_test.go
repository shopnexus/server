package service_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/catalog/repository"
	"github.com/shopnexus/server/internal/catalog/service"
)

type countedSearches struct {
	repository.Searches

	runs *atomic.Int32
}

func (c countedSearches) Search(ctx context.Context, s domain.Search) ([]domain.Hit, error) {
	c.runs.Add(1)
	return c.Searches.Search(ctx, s)
}

// Similar ranks a listing once and answers the kept ranking after, until
// the source changes or the ranking is SimilarTTL old; a listing off sale
// has none.
func TestSimilarKeepsTheRanking(t *testing.T) {
	t.Parallel()
	var runs atomic.Int32
	now := time.Now()
	var clock atomic.Pointer[time.Time]
	clock.Store(&now)
	e := newEnv(t, func(d *service.Deps) {
		d.Searches = countedSearches{Searches: d.Searches, runs: &runs}
		d.Now = func() time.Time { return *clock.Load() }
	})
	ctx := context.Background()
	put := func(title string, price int64) uuid.UUID {
		t.Helper()
		at := time.Now()
		id := uuid.NewV7()
		l := domain.RestoreListing(domain.ListingState{
			ID: id, SellerID: e.account(t), Title: title, Price: price, CategoryCode: "vehicles.bicycle",
			Condition: domain.ConditionUsed, CommuneCode: "00004", Photos: []domain.Photo{{UploadID: uuid.NewV7()}},
			Status: domain.StatusActive, WriteID: id, CreatedAt: at, UpdatedAt: at, PublishedAt: &at,
		})
		if _, err := e.listings.Insert(ctx, l, uuid.Nil()); err != nil {
			t.Fatal(err)
		}
		return id
	}
	source := put("Xe đạp Asama", 1_500_000)
	twin := put("Xe đạp Asama cũ", 1_400_000)
	other := put("Xe đạp Giant", 2_000_000)

	ids, err := e.catalog.Similar(ctx, source)
	if err != nil || !slices.Contains(ids, twin) || !slices.Contains(ids, other) || slices.Contains(ids, source) {
		t.Fatalf("first ranking: %v %v", ids, err)
	}
	if again, againErr := e.catalog.Similar(ctx, source); againErr != nil || !slices.Equal(again, ids) || runs.Load() != 1 {
		t.Fatalf("kept ranking: %v %v, %d runs", again, againErr, runs.Load())
	}

	if _, err = e.db.Exec(ctx, `UPDATE catalog.listings SET title = 'Xe đạp Asama 26 inch' WHERE id = $1`, source); err != nil {
		t.Fatal(err)
	}
	if _, err = e.catalog.Similar(ctx, source); err != nil || runs.Load() != 2 {
		t.Fatalf("an edited source ranks again: %v, %d runs", err, runs.Load())
	}

	later := now.Add(domain.SimilarTTL)
	clock.Store(&later)
	if _, err = e.catalog.Similar(ctx, source); err != nil || runs.Load() != 3 {
		t.Fatalf("an old ranking ranks again: %v, %d runs", err, runs.Load())
	}

	if _, err = e.db.Exec(ctx, `UPDATE catalog.listings SET status = 'hidden' WHERE id = $1`, source); err != nil {
		t.Fatal(err)
	}
	if _, err = e.catalog.Similar(ctx, source); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("a hidden source: %v", err)
	}
}
