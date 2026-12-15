package repository_test

import (
	"bytes"
	"context"
	"slices"
	"testing"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/catalog/repository"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// A kept ranking reads back as written, a new one replaces it, and a Put
// deletes the other rankings computed before expired.
func TestSimilarsKeep(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	ctx := context.Background()
	s := repository.NewSimilars(db)
	bike := item{title: "Xe đạp", cat: "vehicles.bicycle", price: 1_000_000}
	src, old, fresh := put(t, db, bike), put(t, db, bike), put(t, db, bike)
	at := time.Now().UTC().Truncate(time.Microsecond)

	if _, found, err := s.Get(ctx, src); err != nil || found {
		t.Fatalf("none kept yet: %v %v", found, err)
	}
	if err := s.Put(ctx, old, repository.Similar{IDs: []uuid.UUID{src}, Basis: []byte{1}, ComputedAt: at.Add(-7 * time.Hour)}, at.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, fresh, repository.Similar{IDs: []uuid.UUID{src}, Basis: []byte{1}, ComputedAt: at}, at.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	want := repository.Similar{IDs: []uuid.UUID{fresh, old}, Basis: []byte{2}, ComputedAt: at}
	if err := s.Put(ctx, src, repository.Similar{IDs: nil, Basis: []byte{1}, ComputedAt: at}, at.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, src, want, at.Add(-6*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, found, err := s.Get(ctx, src)
	if err != nil || !found || !slices.Equal(got.IDs, want.IDs) || !bytes.Equal(got.Basis, want.Basis) || !got.ComputedAt.Equal(at) {
		t.Fatalf("%+v %v %v", got, found, err)
	}
	if _, found, err = s.Get(ctx, old); err != nil || found {
		t.Fatalf("the expired ranking is deleted: %v %v", found, err)
	}
	if _, found, err = s.Get(ctx, fresh); err != nil || !found {
		t.Fatalf("a ranking in use stays: %v %v", found, err)
	}
}
