package repository_test

import (
	"context"
	"errors"
	"maps"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/shopnexus/server/internal/account/accounttest"
	accountdomain "github.com/shopnexus/server/internal/account/domain"
	"github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/catalog/repository"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/events"
	"github.com/shopnexus/server/internal/platform/page"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

var now = time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)

func listing(t *testing.T, seller uuid.UUID) domain.Listing {
	t.Helper()
	l, err := domain.NewListing(uuid.NewV7(), seller, domain.ListingInput{
		Title: "Xe đạp", Price: 1_500_000, CategoryCode: "vehicles.bicycle", Condition: domain.ConditionUsed,
		CommuneCode: "00004", Photos: []uuid.UUID{uuid.NewV7()},
		Specs: []domain.Spec{{Label: "Size", Value: "M"}},
	}, domain.Refs{CategoryIsLeaf: true, CommuneExists: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// A member's hold is stored with the listing, and Save writes its audit row
// in the same transaction; a stale save writes neither.
func TestSaveHoldWithItsAuditRow(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewListings(db)
	ctx := context.Background()
	l := listing(t, accounttest.New(t, db))
	if _, err := s.Insert(ctx, l, uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	l.Published(nil, now)
	if err := s.Save(ctx, &l, uuid.NewV7(), nil); err != nil {
		t.Fatal(err)
	}
	stale := l
	if err := l.Hold(now, domain.HoldFake, "Hàng nhái"); err != nil {
		t.Fatal(err)
	}
	entry := audit.Entry{Actor: audit.ByCLI("test"), Action: audit.ListingHide, Target: audit.Listing(l.ID()), At: now}
	if err := s.Save(ctx, &l, uuid.NewV7(), &entry); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, &stale, uuid.NewV7(), &entry); !errors.Is(err, repository.ErrConflict) {
		t.Fatalf("stale: %v", err)
	}
	got, err := s.Get(ctx, l.ID())
	if err != nil || got.Status() != domain.StatusHidden || got.HeldAt() == nil || !got.HeldAt().Equal(now) ||
		got.HeldReason() != domain.HoldFake || got.HeldNote() != "Hàng nhái" {
		t.Fatalf("held: %+v %v", got.State(), err)
	}
	var n int
	if err = db.QueryRow(ctx, `SELECT count(*) FROM platform.console_actions WHERE target_kind = 'listing' AND target_id = @id AND action_kind = 'listing.hide'`,
		pgx.StrictNamedArgs{"id": l.ID()}).Scan(&n); err != nil || n != 1 {
		t.Fatalf("audit rows: %d %v", n, err)
	}
}

// A request key the seller posted with gives back that listing, and
// another post under it inserts nothing.
func TestInsertClaimsTheRequestKey(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewListings(db)
	ctx := context.Background()
	seller, key := accounttest.New(t, db), uuid.NewV7()
	first := listing(t, seller)
	for _, l := range []domain.Listing{first, first, listing(t, seller)} {
		if id, err := s.Insert(ctx, l, key); err != nil || id != first.ID() {
			t.Fatalf("insert under the key: %s %v", id, err)
		}
	}
	if id, err := s.ByKey(ctx, seller, key); err != nil || id != first.ID() {
		t.Fatalf("by key: %s %v", id, err)
	}
	other := listing(t, accounttest.New(t, db))
	if id, err := s.Insert(ctx, other, key); err != nil || id != other.ID() {
		t.Fatalf("another seller's same key: %s %v", id, err)
	}
}

func TestInsertGetSave(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewListings(db)
	ctx := context.Background()
	l := listing(t, accounttest.New(t, db))
	if _, err := s.Insert(ctx, l, uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, l.ID())
	if err != nil || got.Title() != "Xe đạp" || got.Specs()[0].Value != "M" || got.Status() != domain.StatusProcessing {
		t.Fatalf("%+v %v", got.State(), err)
	}
	if _, err := s.Get(ctx, uuid.NewV7()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	if _, err := s.Insert(ctx, l, uuid.Nil()); err != nil {
		t.Fatalf("a retried insert: %v", err)
	}
	got.Published(map[uuid.UUID]domain.PhotoKeys{got.Photos()[0].UploadID: {Photo: "media/a.jpg", Thumb: "media/a_thumb.jpg"}}, now)
	ev := events.Event{ID: uuid.NewV7(), Kind: events.ListingPublished, SubjectID: l.ID(), OccurredAt: now}
	if err := s.Save(ctx, &got, uuid.NewV7(), nil, ev); err != nil {
		t.Fatal(err)
	}
	if err := got.Hide(now); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, &got, uuid.NewV7(), nil); err != nil {
		t.Fatalf("second save: %v", err)
	}
	stale := l
	if err := s.Save(ctx, &stale, uuid.NewV7(), nil); !errors.Is(err, repository.ErrConflict) {
		t.Fatalf("stale: %v", err)
	}
	var kind string
	if err := db.QueryRow(ctx, `SELECT kind FROM platform.events WHERE subject_id = @id`, pgx.StrictNamedArgs{"id": l.ID()}).Scan(&kind); err != nil || kind != "listing.published" {
		t.Fatalf("%q %v", kind, err)
	}
	back, _ := s.Get(ctx, l.ID())
	if back.Photos()[0].Keys.Photo != "media/a.jpg" || back.Status() != domain.StatusHidden {
		t.Fatalf("%+v", back.State())
	}
}

// Thirty concurrent posts by one seller leave exactly twenty.
func TestCapHoldsUnderRace(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewListings(db)
	seller := accounttest.New(t, db)
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		ok, full int
	)
	for range 30 {
		wg.Go(func() {
			_, err := s.Insert(context.Background(), listing(t, seller), uuid.Nil())
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, domain.ErrCapReached):
				full++
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if ok != 20 || full != 10 {
		t.Fatalf("%d inserted, %d refused", ok, full)
	}
}

func TestListBySeller(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewListings(db)
	ctx := context.Background()
	seller := accounttest.New(t, db)
	ids := make([]uuid.UUID, 0, 3)
	for range 3 {
		l := listing(t, seller)
		if _, err := s.Insert(ctx, l, uuid.Nil()); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, l.ID())
	}
	if _, err := s.Insert(ctx, listing(t, accounttest.New(t, db)), uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	first, err := s.ListBySeller(ctx, seller, domain.OnSale, nil, page.Request{Limit: 2})
	if err != nil || len(first) != 3 || first[0].ID() != ids[2] {
		t.Fatalf("first page: %d %v", len(first), err)
	}
	rest, _ := s.ListBySeller(ctx, seller, domain.OnSale, nil, page.Request{Cursor: ids[1], Limit: 2})
	if len(rest) != 1 || rest[0].ID() != ids[0] {
		t.Fatalf("after the cursor: %d", len(rest))
	}
	if sold, _ := s.ListBySeller(ctx, seller, []domain.Status{domain.StatusSold}, nil, page.Request{Limit: 2}); len(sold) != 0 {
		t.Fatalf("sold: %d", len(sold))
	}
	if left, _ := s.ListBySeller(ctx, seller, domain.OnSale, []uuid.UUID{ids[1]}, page.Request{}); len(left) != 2 ||
		left[0].ID() != ids[2] || left[1].ID() != ids[0] {
		t.Fatalf("leaving one out: %d", len(left))
	}
}

// A listing coming back on sale counts toward the cap: unmarking a sale is
// refused while the seller has twenty on sale.
func TestSaveBackOnSaleHoldsTheCap(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewListings(db)
	ctx := context.Background()
	seller := accounttest.New(t, db)
	sold := listing(t, seller)
	if _, err := s.Insert(ctx, sold, uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	sold.Published(map[uuid.UUID]domain.PhotoKeys{}, now)
	if err := sold.MarkSold(now); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, &sold, uuid.NewV7(), nil); err != nil {
		t.Fatal(err)
	}
	others := make([]domain.Listing, 0, domain.MaxOnSale)
	for range domain.MaxOnSale {
		l := listing(t, seller)
		if _, err := s.Insert(ctx, l, uuid.Nil()); err != nil {
			t.Fatal(err)
		}
		others = append(others, l)
	}
	if err := sold.UnmarkSold(now); err != nil {
		t.Fatal(err)
	}
	unsold := sold
	if err := s.Save(ctx, &unsold, uuid.NewV7(), nil); !errors.Is(err, domain.ErrCapReached) {
		t.Fatalf("at the cap: %v", err)
	}
	if err := others[0].Delete(now); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, &others[0], uuid.NewV7(), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, &sold, uuid.NewV7(), nil); err != nil {
		t.Fatalf("below the cap: %v", err)
	}
}

// Discard removes a listing the post flow inserted and could not finish.
func TestDiscard(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewListings(db)
	ctx := context.Background()
	l := listing(t, accounttest.New(t, db))
	if _, err := s.Insert(ctx, l, uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.Discard(ctx, l.ID()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Get(ctx, l.ID()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("still there: %v", err)
	}
}

func TestGetMany(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewListings(db)
	ctx := context.Background()
	seller := accounttest.New(t, db)
	a, b := listing(t, seller), listing(t, seller)
	for _, l := range []domain.Listing{a, b} {
		if _, err := s.Insert(ctx, l, uuid.Nil()); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.GetMany(ctx, []uuid.UUID{a.ID(), b.ID(), uuid.NewV7()})
	if err != nil || len(got) != 2 {
		t.Fatalf("%d %v", len(got), err)
	}
}

func TestReservedRoundTrip(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewListings(db)
	ctx := context.Background()
	l := listing(t, accounttest.New(t, db))
	if _, err := s.Insert(ctx, l, uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	l.Published(map[uuid.UUID]domain.PhotoKeys{}, now)
	order := uuid.NewV7()
	if _, err := l.Reserve(order, now); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, &l, uuid.NewV7(), nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, l.ID())
	if err != nil || got.Status() != domain.StatusReserved || got.ReservedFor() != order {
		t.Fatalf("%+v %v", got.State(), err)
	}
	got.Release(order, now)
	if err = s.Save(ctx, &got, uuid.NewV7(), nil); err != nil {
		t.Fatal(err)
	}
	if got, err = s.Get(ctx, l.ID()); err != nil || got.ReservedFor() != (uuid.UUID{}) {
		t.Fatalf("%+v %v", got.State(), err)
	}
}

// A sale through an order keeps the order; a sale off the app keeps none.
func TestSoldOrderRoundTrip(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewListings(db)
	ctx := context.Background()
	seller := accounttest.New(t, db)
	l, hand := listing(t, seller), listing(t, seller)
	for _, x := range []*domain.Listing{&l, &hand} {
		if _, err := s.Insert(ctx, *x, uuid.Nil()); err != nil {
			t.Fatal(err)
		}
		x.Published(map[uuid.UUID]domain.PhotoKeys{}, now)
	}
	order := uuid.NewV7()
	if _, err := l.Reserve(order, now); err != nil || !l.SellTo(order, now) {
		t.Fatalf("sell: %v", err)
	}
	if err := hand.MarkSold(now); err != nil {
		t.Fatal(err)
	}
	for _, x := range []*domain.Listing{&l, &hand} {
		if err := s.Save(ctx, x, uuid.NewV7(), nil); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Get(ctx, l.ID())
	if err != nil || got.SoldOrder() == nil || *got.SoldOrder() != order {
		t.Fatalf("order's sale: %+v %v", got.State(), err)
	}
	if !errors.Is(got.UnmarkSold(now), domain.ErrStateConflict) {
		t.Fatal("unmarked an order's sale")
	}
	if got, err = s.Get(ctx, hand.ID()); err != nil || got.SoldOrder() != nil {
		t.Fatalf("hand sale: %+v %v", got.State(), err)
	}
}

// An erased seller's listing is refused, and no row lands.
func TestInsertRefusesATombstone(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewListings(db)
	ctx := context.Background()
	gone := accounttest.New(t, db)
	if _, err := db.Exec(ctx, `UPDATE account.accounts
SET status = 'deleted', deleted_at = now(), display_name = NULL, bio = NULL, avatar_key = NULL WHERE id = @id`,
		pgx.StrictNamedArgs{"id": gone}); err != nil {
		t.Fatal(err)
	}
	l := listing(t, gone)
	if _, err := s.Insert(ctx, l, uuid.Nil()); !errors.Is(err, accountdomain.ErrSessionRevoked) {
		t.Fatalf("insert: %v", err)
	}
	if _, err := s.Get(ctx, l.ID()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("get: %v", err)
	}
}

// CountByStatus counts the seller's listings in each status and no one
// else's.
func TestCountByStatus(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewListings(db)
	ctx := context.Background()
	seller, other := accounttest.New(t, db), accounttest.New(t, db)
	put := func(seller uuid.UUID, change func(l *domain.Listing)) {
		t.Helper()
		l := listing(t, seller)
		if _, err := s.Insert(ctx, l, uuid.Nil()); err != nil {
			t.Fatal(err)
		}
		if change == nil {
			return
		}
		l.Published(map[uuid.UUID]domain.PhotoKeys{}, now)
		change(&l)
		if err := s.Save(ctx, &l, uuid.NewV7(), nil); err != nil {
			t.Fatal(err)
		}
	}
	put(seller, nil)
	put(seller, func(*domain.Listing) {})
	put(seller, func(l *domain.Listing) { _, _ = l.Reserve(uuid.NewV7(), now) })
	put(seller, func(l *domain.Listing) { _ = l.MarkSold(now) })
	put(seller, func(l *domain.Listing) { _ = l.MarkSold(now) })
	put(other, func(*domain.Listing) {})
	got, err := s.CountByStatus(ctx, seller)
	want := map[domain.Status]int{domain.StatusProcessing: 1, domain.StatusActive: 1, domain.StatusReserved: 1, domain.StatusSold: 2}
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("%v %v", got, err)
	}
	if got, err = s.CountByStatus(ctx, uuid.NewV7()); err != nil || len(got) != 0 {
		t.Fatalf("no listings: %v %v", got, err)
	}
	want[domain.StatusActive]++ // other's
	if got, err = s.CountCreatedSince(ctx, time.Time{}); err != nil || !maps.Equal(got, want) {
		t.Fatalf("everyone's: %v %v", got, err)
	}
	if got, err = s.CountCreatedSince(ctx, time.Now().Add(time.Hour)); err != nil || len(got) != 0 {
		t.Fatalf("created since a later time: %v %v", got, err)
	}
	if got, err = s.CountAll(ctx); err != nil || !maps.Equal(got, want) {
		t.Fatalf("all: %v %v", got, err)
	}
}

// Insert gives a listing the first of its ID's codes no listing holds, and
// IDsByCode finds it by that code.
func TestInsertGivesAFreeCode(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewListings(db)
	ctx := context.Background()
	seller := accounttest.New(t, db)
	a, b := listing(t, seller), listing(t, seller)
	if _, err := s.Insert(ctx, a, uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	// a takes the code b would get first.
	if _, err := db.Exec(ctx, `UPDATE catalog.listings SET code = catalog.listing_code(@b, 0) WHERE id = @a`,
		pgx.StrictNamedArgs{"a": a.ID(), "b": b.ID()}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Insert(ctx, b, uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, b.ID())
	if err != nil {
		t.Fatal(err)
	}
	var second string
	if err = db.QueryRow(ctx, `SELECT catalog.listing_code(@b, 1)`, pgx.StrictNamedArgs{"b": b.ID()}).Scan(&second); err != nil {
		t.Fatal(err)
	}
	if code := got.State().Code; code != second || got.Slug() != "xe-dap-"+second {
		t.Fatalf("code %q, slug %q; want %q", code, got.Slug(), second)
	}
	ids, err := s.IDsByCode(ctx, []string{second, "zzzzzzzz"})
	if err != nil || len(ids) != 1 || ids[second] != b.ID() {
		t.Fatalf("IDsByCode = %v, %v", ids, err)
	}
}

// A price change is stored with the listing and comes back from every read
// the cards are built from.
func TestSaveKeepsThePriceChange(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewListings(db)
	ctx := context.Background()
	seller := accounttest.New(t, db)
	l := listing(t, seller)
	if _, err := s.Insert(ctx, l, uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	l.Published(nil, now)
	if err := s.Save(ctx, &l, uuid.NewV7(), nil); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx, l.ID()); err != nil || got.State().PriceChangedAt != nil {
		t.Fatalf("a listing never repriced: %+v %v", got.State(), err)
	}
	d := domain.ListingInput{
		Title: "Xe đạp", Price: 1_200_000, CategoryCode: "vehicles.bicycle", Condition: domain.ConditionUsed,
		CommuneCode: "00004", Photos: l.Uploads(), Specs: l.Specs(),
	}
	at := now.Add(time.Hour)
	if err := l.Edit(d, domain.Refs{CategoryIsLeaf: true, CommuneExists: true}, at); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, &l, uuid.NewV7(), nil); err != nil {
		t.Fatal(err)
	}
	one, err := s.Get(ctx, l.ID())
	if err != nil {
		t.Fatal(err)
	}
	many, err := s.GetMany(ctx, []uuid.UUID{l.ID()})
	if err != nil || len(many) != 1 {
		t.Fatalf("get many: %d %v", len(many), err)
	}
	mine, err := s.ListBySeller(ctx, seller, domain.OnSale, nil, page.Request{Limit: 10})
	if err != nil || len(mine) != 1 {
		t.Fatalf("list: %d %v", len(mine), err)
	}
	for _, got := range []domain.Listing{one, many[0], mine[0]} {
		if drop, ok := got.PriceDrop(at); !ok || drop.PreviousPrice != 1_500_000 || !drop.DroppedAt.Equal(at) {
			t.Fatalf("read back %+v %v", drop, ok)
		}
	}
}
