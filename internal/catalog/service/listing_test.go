package service_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/shopnexus/server/internal/account/accounttest"
	accountdomain "github.com/shopnexus/server/internal/account/domain"
	accountsvc "github.com/shopnexus/server/internal/account/service"

	"github.com/shopnexus/server/internal/catalog/domain"
	"github.com/shopnexus/server/internal/catalog/service"
	mediadomain "github.com/shopnexus/server/internal/media/domain"
	"github.com/shopnexus/server/internal/media/mediatest"
	mediarepo "github.com/shopnexus/server/internal/media/repository"
	"github.com/shopnexus/server/internal/platform/apperr"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/locale"
	"github.com/shopnexus/server/internal/platform/page"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// Posting refuses a suspended account, then an account with no phone, then
// a seller at the cap, then a bad draft, then an upload that is not the
// seller's.
//
// UC-LST-01 E1, E2, E4, E5, E8.
func TestPostChecksInOrder(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	bad := draft()
	bad.CategoryCode = "phones" // a root, not a subcategory

	suspended := e.account(t)
	if _, err := e.accounts.Suspend(ctx, accountsvc.SuspendInput{ID: suspended, Reason: "spam", By: audit.ByCLI("test")}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.catalog.Post(ctx, suspended, uuid.NewV7(), bad, locale.Vietnamese); !errors.Is(err, accountdomain.ErrSuspended) {
		t.Fatalf("suspended: %v", err)
	}
	if _, err := e.catalog.Post(ctx, e.account(t), uuid.NewV7(), bad, locale.Vietnamese); !errors.Is(err, accountdomain.ErrPhoneRequired) {
		t.Fatalf("an account without a phone: %v", err)
	}
	if _, err := e.catalog.Post(ctx, e.seller(t), uuid.NewV7(), bad, locale.Vietnamese); !errors.Is(err, domain.ErrInvalidListing) {
		t.Fatalf("a seller with a phone reaches the draft's checks: %v", err)
	}

	full := e.seller(t)
	for range domain.MaxOnSale {
		l, err := domain.NewListing(uuid.NewV7(), full, draft(uuid.NewV7()), domain.Refs{CategoryIsLeaf: true, CommuneExists: true}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, err = e.listings.Insert(ctx, l, uuid.Nil()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.catalog.Post(ctx, full, uuid.NewV7(), bad, locale.Vietnamese); !errors.Is(err, domain.ErrCapReached) {
		t.Fatalf("cap: %v", err)
	}

	seller := e.seller(t)
	bad.Photos = []uuid.UUID{e.upload(t, seller, mediatest.JPEG(t, 64, 48))}
	bad.CommuneCode = "99999"
	_, err := e.catalog.Post(ctx, seller, uuid.NewV7(), bad, locale.Vietnamese)
	if ae, ok := errors.AsType[*apperr.Error](err); !ok || !errors.Is(err, domain.ErrInvalidListing) ||
		ae.Fields["category_code"] == "" || ae.Fields["commune_code"] == "" {
		t.Fatalf("bad draft: %v", err)
	}
	theirs := e.upload(t, e.seller(t), mediatest.JPEG(t, 64, 48))
	if _, err = e.catalog.Post(ctx, seller, uuid.NewV7(), draft(theirs), locale.Vietnamese); !errors.Is(err, mediadomain.ErrInvalidUpload) {
		t.Fatalf("someone else's upload: %v", err)
	}
}

// A posted listing turns active once its photos are processed, and a
// repeated post returns it.
//
// UC-LST-01 A6.
func TestPostPublishes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller := e.seller(t)
	d := draft(e.upload(t, seller, mediatest.JPEG(t, 64, 48)))
	key := uuid.NewV7()
	posted, err := e.catalog.Post(ctx, seller, key, d, locale.Vietnamese)
	if err != nil || posted.Status != domain.StatusProcessing || posted.Location.Province.DisplayName == "" {
		t.Fatalf("%+v %v", posted, err)
	}
	again, err := e.catalog.Post(ctx, seller, key, d, locale.Vietnamese)
	if err != nil || again.ID != posted.ID {
		t.Fatalf("repeat: %+v %v", again, err)
	}
	v := e.settle(t, seller, posted.ID)
	if v.Status != domain.StatusActive || v.PublishedAt == nil || v.Photos[0].URL == "" || v.Photos[0].ThumbURL == "" {
		t.Fatalf("%+v", v)
	}
	if got := pgtest.EventKinds(t, e.db, posted.ID); !slices.Equal(got, []string{"listing.published"}) {
		t.Fatalf("events %v", got)
	}
	if _, err = e.catalog.Get(ctx, nil, posted.ID, locale.Vietnamese); err != nil {
		t.Fatalf("a buyer: %v", err)
	}
}

// A photo processing refuses rejects the listing with the reason; an edit
// that drops it sends the listing through processing again.
//
// UC-LST-01 E3.
func TestPublishRejects(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller := e.seller(t)
	good, broken := e.upload(t, seller, mediatest.JPEG(t, 64, 48)), e.upload(t, seller, []byte("not a jpeg at all"))
	posted, err := e.catalog.Post(ctx, seller, uuid.NewV7(), draft(good, broken), locale.Vietnamese)
	if err != nil {
		t.Fatal(err)
	}
	v := e.settle(t, seller, posted.ID)
	if v.Status != domain.StatusRejected || v.Photos[1].Failure == "" || v.Photos[1].FailureCode != mediadomain.FailWrongType || v.Photos[0].Failure != "" {
		t.Fatalf("%+v", v)
	}
	var rejected int
	if err = e.db.QueryRow(ctx, `SELECT count(*) FROM platform.events WHERE kind = 'listing.rejected' AND subject_id = @id`,
		pgx.StrictNamedArgs{"id": posted.ID}).Scan(&rejected); err != nil || rejected != 1 {
		t.Fatalf("listing.rejected: %d %v", rejected, err)
	}
	if _, err = e.catalog.Get(ctx, nil, posted.ID, locale.Vietnamese); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("a buyer sees a rejected listing: %v", err)
	}
	if _, err = e.catalog.Edit(ctx, seller, posted.ID, draft(good), locale.Vietnamese); err != nil {
		t.Fatal(err)
	}
	if v = e.settle(t, seller, posted.ID); v.Status != domain.StatusActive {
		t.Fatalf("%+v", v)
	}
}

// An edit that adds a photo takes the listing off sale until the photo is
// processed; one that changes only text keeps it on sale.
//
// UC-LST-02 E2.
func TestEdit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller := e.seller(t)
	v := e.active(t, seller)
	d := draft(v.Photos[0].UploadID)
	d.Title = "iPhone 13 zin"
	edited, err := e.catalog.Edit(ctx, seller, v.ID, d, locale.Vietnamese)
	if err != nil || edited.Status != domain.StatusActive || edited.Title != "iPhone 13 zin" {
		t.Fatalf("%+v %v", edited, err)
	}
	d.Photos = append(d.Photos, e.upload(t, seller, mediatest.JPEG(t, 64, 48)))
	if edited, err = e.catalog.Edit(ctx, seller, v.ID, d, locale.Vietnamese); err != nil || edited.Status != domain.StatusProcessing {
		t.Fatalf("%+v %v", edited, err)
	}
	if v = e.settle(t, seller, v.ID); v.Status != domain.StatusActive || v.Photos[1].URL == "" {
		t.Fatalf("%+v", v)
	}
	want := []string{"listing.published", "listing.updated", "listing.updated", "listing.published"}
	if got := pgtest.EventKinds(t, e.db, v.ID); !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
	rows, err := e.db.Query(ctx, `SELECT coalesce((payload->>'first')::bool, false) FROM platform.events
WHERE subject_id = @id AND kind = 'listing.published' ORDER BY id`, pgx.StrictNamedArgs{"id": v.ID})
	if err != nil {
		t.Fatal(err)
	}
	firsts, err := pgx.CollectRows(rows, pgx.RowTo[bool])
	if err != nil || !slices.Equal(firsts, []bool{true, false}) {
		t.Fatalf("first flags %v %v, want [true false]", firsts, err)
	}
	if _, err = e.catalog.Edit(ctx, e.seller(t), v.ID, d, locale.Vietnamese); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("another seller: %v", err)
	}
}

// A lower price shows on the listing and its card with the price before;
// a raise after it shows none.
//
// UC-LST-02 A4.
func TestEditShowsAPriceDrop(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller := e.seller(t)
	v := e.active(t, seller)
	d := draft(v.Photos[0].UploadID)
	d.Price = 8_000_000
	edited, err := e.catalog.Edit(ctx, seller, v.ID, d, locale.Vietnamese)
	if err != nil || edited.PriceDrop == nil || edited.PriceDrop.PreviousPrice != v.Price {
		t.Fatalf("the edit: %+v %v", edited.PriceDrop, err)
	}
	cards, err := e.catalog.SellerListings(ctx, seller, domain.Near{}, nil, page.Request{})
	if err != nil || len(cards.Items) != 1 || cards.Items[0].PriceDrop == nil || *cards.Items[0].PriceDrop != *edited.PriceDrop {
		t.Fatalf("the card: %+v %v", cards.Items, err)
	}
	d.Price = 8_500_000
	if edited, err = e.catalog.Edit(ctx, seller, v.ID, d, locale.Vietnamese); err != nil || edited.PriceDrop != nil {
		t.Fatalf("after a raise: %+v %v", edited.PriceDrop, err)
	}
}

// An edit that breaks a listing rule is refused with the fields it breaks,
// and the listing keeps its content.
//
// UC-LST-02 E3 · BR-LST-03.
func TestEditRefusesABadListing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller := e.seller(t)
	v := e.active(t, seller)
	d := draft(v.Photos[0].UploadID)
	d.Title = strings.Repeat("x", domain.MaxTitle+1)
	d.Price = domain.MinPrice - 1_000
	_, err := e.catalog.Edit(ctx, seller, v.ID, d, locale.Vietnamese)
	if ae, ok := errors.AsType[*apperr.Error](err); !ok || !errors.Is(err, domain.ErrInvalidListing) ||
		ae.Fields["title"] == "" || ae.Fields["price"] == "" {
		t.Fatalf("bad edit: %v", err)
	}
	got, err := e.catalog.Get(ctx, &seller, v.ID, locale.Vietnamese)
	if err != nil || got.Title != v.Title || got.Price != v.Price || got.Status != domain.StatusActive {
		t.Fatalf("the listing changed: %+v %v", got, err)
	}
}

// Each transition records its event; one the state does not allow is a
// conflict, and another seller's listing is not found.
//
// UC-LST-02 A2, E1, E2.
func TestTransitions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller := e.seller(t)
	id := e.active(t, seller).ID
	other := e.seller(t)
	if _, err := e.catalog.Hide(ctx, other, id, locale.Vietnamese); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("another seller: %v", err)
	}
	steps := []struct {
		name string
		do   func(context.Context, uuid.UUID, uuid.UUID, locale.Tag) (service.ListingView, error)
		want domain.Status
	}{
		{"hide", e.catalog.Hide, domain.StatusHidden},
		{"unhide", e.catalog.Unhide, domain.StatusActive},
		{"mark sold", e.catalog.MarkSold, domain.StatusSold},
		{"unmark sold", e.catalog.UnmarkSold, domain.StatusActive},
	}
	for _, s := range steps {
		if v, err := s.do(ctx, seller, id, locale.Vietnamese); err != nil || v.Status != s.want {
			t.Fatalf("%s: %+v %v", s.name, v, err)
		}
	}
	if _, err := e.catalog.Unhide(ctx, seller, id, locale.Vietnamese); !errors.Is(err, domain.ErrStateConflict) {
		t.Fatalf("unhide active: %v", err)
	}
	if err := e.catalog.Delete(ctx, seller, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.catalog.Get(ctx, &seller, id, locale.Vietnamese); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("deleted: %v", err)
	}
	want := []string{
		"listing.published", "listing.hidden", "listing.unhidden", "listing.sold", "listing.unsold", "listing.deleted",
	}
	if got := pgtest.EventKinds(t, e.db, id); !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
}

// Only the seller sees a listing that is not active.
func TestGetHidesFromOthers(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller := e.seller(t)
	id := e.active(t, seller).ID
	if _, err := e.catalog.Hide(ctx, seller, id, locale.Vietnamese); err != nil {
		t.Fatal(err)
	}
	if v, err := e.catalog.Get(ctx, &seller, id, locale.Vietnamese); err != nil || v.Status != domain.StatusHidden {
		t.Fatalf("seller: %+v %v", v, err)
	}
	other := e.seller(t)
	for _, viewer := range []*uuid.UUID{nil, &other} {
		if _, err := e.catalog.Get(ctx, viewer, id, locale.Vietnamese); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("viewer %v: %v", viewer, err)
		}
	}
	if _, err := e.catalog.Get(ctx, nil, uuid.NewV7(), locale.Vietnamese); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

// The on-sale pane holds every listing not sold or deleted; the sold pane
// holds the sold ones.
func TestListMine(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller := e.seller(t)
	sold := e.active(t, seller).ID
	if _, err := e.catalog.MarkSold(ctx, seller, sold, locale.Vietnamese); err != nil {
		t.Fatal(err)
	}
	hidden := e.active(t, seller).ID
	if _, err := e.catalog.Hide(ctx, seller, hidden, locale.Vietnamese); err != nil {
		t.Fatal(err)
	}
	gone := e.active(t, seller).ID
	if err := e.catalog.Delete(ctx, seller, gone); err != nil {
		t.Fatal(err)
	}
	onSale, err := e.catalog.ListMine(ctx, seller, service.PaneOnSale, page.Request{}, locale.Vietnamese)
	if err != nil || len(onSale.Items) != 1 || onSale.Items[0].ID != hidden {
		t.Fatalf("on sale: %+v %v", onSale, err)
	}
	soldPane, err := e.catalog.ListMine(ctx, seller, service.PaneSold, page.Request{}, locale.Vietnamese)
	if err != nil || len(soldPane.Items) != 1 || soldPane.Items[0].ID != sold {
		t.Fatalf("sold: %+v %v", soldPane, err)
	}
}

func TestCategoriesAndRegions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	cats, err := e.catalog.Categories(ctx, locale.Vietnamese)
	if err != nil || len(cats) != 97 {
		t.Fatalf("%d %v", len(cats), err)
	}
	provinces, err := e.catalog.Provinces(ctx)
	if err != nil || len(provinces) != 34 {
		t.Fatalf("%d %v", len(provinces), err)
	}
	communes, err := e.catalog.Communes(ctx, provinces[0].Code)
	if err != nil || len(communes) == 0 {
		t.Fatalf("%d %v", len(communes), err)
	}
}

func TestSummariesReadEveryStatus(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seller := e.seller(t)
	l := e.active(t, seller)
	ctx := context.Background()
	if _, err := e.catalog.Hide(ctx, seller, l.ID, locale.Vietnamese); err != nil {
		t.Fatal(err)
	}
	unknown := uuid.NewV7()
	got, err := e.catalog.Summaries(ctx, []uuid.UUID{l.ID, unknown})
	if err != nil {
		t.Fatal(err)
	}
	s, ok := got[l.ID]
	if !ok || s.Status != domain.StatusHidden || s.SellerID != seller || s.Price != 9_500_000 || !s.AllowOffers ||
		s.CoverThumbURL == "" {
		t.Fatalf("%+v", got)
	}
	if _, ok := got[unknown]; ok {
		t.Fatal("an unknown id is in the map")
	}
	if err = e.catalog.Delete(ctx, seller, l.ID); err != nil {
		t.Fatal(err)
	}
	got, err = e.catalog.Summaries(ctx, []uuid.UUID{l.ID})
	if err != nil || got[l.ID].Status != domain.StatusDeleted {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestReserveFlow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller := e.seller(t)
	l := e.active(t, seller)
	order, other := uuid.NewV7(), uuid.NewV7()
	for range 2 {
		if err := e.catalog.Reserve(ctx, l.ID, order); err != nil {
			t.Fatal(err)
		}
	}
	if v, err := e.catalog.Get(ctx, nil, l.ID, locale.Vietnamese); err != nil || v.Status != domain.StatusReserved {
		t.Fatalf("a stranger reads: %+v %v", v, err)
	}
	if got, err := e.catalog.Summaries(ctx, []uuid.UUID{l.ID}); err != nil || got[l.ID].ReservedFor != order {
		t.Fatalf("summary: %+v %v", got, err)
	}
	if _, err := e.catalog.Hide(ctx, seller, l.ID, locale.Vietnamese); !errors.Is(err, domain.ErrStateConflict) {
		t.Fatalf("hide: %v", err)
	}
	if err := e.catalog.Release(ctx, l.ID, other); err != nil {
		t.Fatal(err)
	}
	if v, _ := e.catalog.Get(ctx, &seller, l.ID, locale.Vietnamese); v.Status != domain.StatusReserved {
		t.Fatalf("released for another order: %s", v.Status)
	}
	if err := e.catalog.Release(ctx, l.ID, order); err != nil {
		t.Fatal(err)
	}
	if v, _ := e.catalog.Get(ctx, &seller, l.ID, locale.Vietnamese); v.Status != domain.StatusActive {
		t.Fatalf("release: %s", v.Status)
	}
	if err := e.catalog.Reserve(ctx, l.ID, order); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := e.catalog.SellTo(ctx, l.ID, order, uuid.NewV7()); err != nil {
			t.Fatal(err)
		}
	}
	if v, _ := e.catalog.Get(ctx, &seller, l.ID, locale.Vietnamese); v.Status != domain.StatusSold || v.SoldAt == nil {
		t.Fatalf("sell: %+v", v)
	}
	// The order's sale stays: the seller cannot put it back on sale.
	if _, err := e.catalog.UnmarkSold(ctx, seller, l.ID, locale.Vietnamese); !errors.Is(err, domain.ErrStateConflict) {
		t.Fatalf("unmark an order's sale: %v", err)
	}
	k := pgtest.EventKinds(t, e.db, l.ID)
	if want := []string{"listing.published", "listing.reserved", "listing.released", "listing.reserved", "listing.sold"}; !slices.Equal(k, want) {
		t.Fatalf("events %v", k)
	}
}

func TestReserveRefuses(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller := e.seller(t)
	l := e.active(t, seller)
	if _, err := e.catalog.Hide(ctx, seller, l.ID, locale.Vietnamese); err != nil {
		t.Fatal(err)
	}
	if err := e.catalog.Reserve(ctx, l.ID, uuid.NewV7()); !errors.Is(err, domain.ErrStateConflict) {
		t.Fatalf("hidden: %v", err)
	}
	if err := e.catalog.Reserve(ctx, uuid.NewV7(), uuid.NewV7()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestPlaces(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	got, err := e.catalog.Places(context.Background(), []string{"00004", "nope"})
	p := got["00004"]
	if err != nil || len(got) != 1 || p.Commune.DisplayName == "" || p.Province.DisplayName == "" || p.Commune.Code != "00004" {
		t.Fatalf("%+v %v", got, err)
	}
}

// Locate names the commune nearest a point, and none for a point 30 km
// from every commune.
func TestLocate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	places, err := e.catalog.Places(ctx, []string{"00004"})
	if err != nil {
		t.Fatal(err)
	}
	want := places["00004"]
	got, err := e.catalog.Locate(ctx, domain.Point{Lat: want.Lat + 0.001, Lng: want.Lng})
	if err != nil || got != want {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err = e.catalog.Locate(ctx, domain.Point{Lat: 48.85, Lng: 2.35}); !errors.Is(err, domain.ErrNoCommuneNear) {
		t.Fatalf("Paris: %+v %v", got, err)
	}
}

// A photo the server copied from the seller's listing elsewhere is marked
// for everyone who reads the listing, and an edit keeps the mark.
//
// UC-LST-01 A5.
func TestCopiedPhotosAreMarked(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller, buyer := e.seller(t), e.account(t)
	copied := uuid.NewV7()
	if err := e.media.SavePhoto(ctx, seller, copied, mediatest.JPEG(t, 64, 48), "image/jpeg", mediadomain.OriginLink); err != nil {
		t.Fatal(err)
	}
	own := e.upload(t, seller, mediatest.JPEG(t, 64, 48))
	posted, err := e.catalog.Post(ctx, seller, uuid.NewV7(), draft(copied, own), locale.Vietnamese)
	if err != nil {
		t.Fatal(err)
	}
	l := e.settle(t, seller, posted.ID)
	if l.Status != domain.StatusActive || !l.Photos[0].Copied || l.Photos[1].Copied {
		t.Fatalf("%+v", l.Photos)
	}
	d := draft(copied, own)
	d.Title = "iPhone 13 128GB, pin 90%"
	if _, err = e.catalog.Edit(ctx, seller, l.ID, d, locale.Vietnamese); err != nil {
		t.Fatal(err)
	}
	l = e.settle(t, seller, l.ID)
	if !l.Photos[0].Copied || l.Photos[1].Copied {
		t.Fatalf("after an edit: %+v", l.Photos)
	}
	seen, err := e.catalog.Get(ctx, &buyer, l.ID, locale.Vietnamese)
	if err != nil || !seen.Photos[0].Copied || seen.Photos[1].Copied {
		t.Fatalf("as a buyer reads it: %+v %v", seen.Photos, err)
	}
}

// A member's hold hides an active listing, refuses the seller's unhide and
// writes listing.hide; lifting it puts the listing back on sale.
//
// UC-LST-02 E5.
func TestHoldAndLift(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller := e.seller(t)
	id := e.active(t, seller).ID
	by := audit.ByCLI("test")

	got, err := e.catalog.Hold(ctx, id, by, domain.HoldScam, "")
	if err != nil || got.ID != id || got.Status != domain.StatusHidden || got.PhotoURL == "" || got.CreatedAt.IsZero() {
		t.Fatalf("hold: %+v %v", got, err)
	}
	if v, getErr := e.catalog.Get(ctx, &seller, id, locale.Vietnamese); getErr != nil || !v.Held || v.HeldReason != domain.HoldScam {
		t.Fatalf("the seller's view: %+v %v", v, getErr)
	}
	if sum, _, sumErr := e.catalog.Summary(ctx, id); sumErr != nil || sum.HeldReason != domain.HoldScam {
		t.Fatalf("summary: %+v %v", sum, sumErr)
	}
	if _, err = e.catalog.Hold(ctx, id, by, domain.HoldScam, ""); !errors.Is(err, domain.ErrStateConflict) {
		t.Fatalf("hold twice: %v", err)
	}
	if _, err = e.catalog.Unhide(ctx, seller, id, locale.Vietnamese); !errors.Is(err, domain.ErrHeld) {
		t.Fatalf("the seller unhides: %v", err)
	}
	if got, err = e.catalog.Lift(ctx, id, by); err != nil || got.Status != domain.StatusActive {
		t.Fatalf("lift: %+v %v", got, err)
	}
	if _, err = e.catalog.Lift(ctx, id, by); !errors.Is(err, domain.ErrStateConflict) {
		t.Fatalf("lift twice: %v", err)
	}
	var actions []string
	rows, err := e.db.Query(ctx, `SELECT action_kind || ' ' || (details->>'account_id') FROM platform.console_actions WHERE target_id = @id ORDER BY id`,
		pgx.StrictNamedArgs{"id": id})
	if err == nil {
		actions, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil || !slices.Equal(actions, []string{"listing.hide " + seller.String(), "listing.unhide " + seller.String()}) {
		t.Fatalf("audit: %v %v", actions, err)
	}

	if _, err = e.catalog.Hold(ctx, uuid.NewV7(), by, domain.HoldScam, ""); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	gone := e.active(t, seller).ID
	if err = e.catalog.Delete(ctx, seller, gone); err != nil {
		t.Fatal(err)
	}
	if _, err = e.catalog.Hold(ctx, gone, by, domain.HoldScam, ""); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("deleted: %v", err)
	}
	reported, err := e.catalog.ReportedListings(ctx, []uuid.UUID{id, gone, uuid.NewV7()})
	if err != nil || len(reported) != 2 || reported[gone].Status != domain.StatusDeleted {
		t.Fatalf("reported listings: %+v %v", reported, err)
	}
}

// Reprice changes the seller's listing's price alone with listing.updated;
// the same price writes nothing, and another seller's listing is not
// found.
func TestReprice(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller := e.seller(t)
	v := e.active(t, seller)
	if err := e.catalog.Reprice(ctx, seller, v.ID, v.Price); err != nil {
		t.Fatal(err)
	}
	if err := e.catalog.Reprice(ctx, seller, v.ID, 8_000_000); err != nil {
		t.Fatal(err)
	}
	got, err := e.catalog.Get(ctx, &seller, v.ID, locale.Vietnamese)
	if err != nil || got.Price != 8_000_000 || got.Title != v.Title || got.PriceDrop == nil {
		t.Fatalf("%+v %v", got, err)
	}
	kinds := pgtest.EventKinds(t, e.db, v.ID)
	if updated := len(slices.DeleteFunc(slices.Clone(kinds), func(k string) bool { return k != "listing.updated" })); updated != 1 {
		t.Fatalf("events %v", kinds)
	}
	if err = e.catalog.Reprice(ctx, e.seller(t), v.ID, 7_000_000); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("another seller: %v", err)
	}
}

// A suspended seller cannot edit a listing, but still hides, shows, marks
// sold and deletes it.
//
// UC-LST-02 E4 · BR-LST-02.
func TestASuspendedSellerOnlyMovesListings(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller := e.seller(t)
	v := e.active(t, seller)
	accounttest.Suspend(t, e.accounts, seller)
	d := draft(v.Photos[0].UploadID)
	d.Title = "iPhone 13 zin"
	if _, err := e.catalog.Edit(ctx, seller, v.ID, d, locale.Vietnamese); !errors.Is(err, accountdomain.ErrSuspended) {
		t.Fatalf("edit: %v", err)
	}
	if got, err := e.catalog.Get(ctx, &seller, v.ID, locale.Vietnamese); err != nil || got.Title != v.Title {
		t.Fatalf("the refused edit changed the listing: %+v %v", got, err)
	}
	steps := []struct {
		name string
		do   func(context.Context, uuid.UUID, uuid.UUID, locale.Tag) (service.ListingView, error)
		want domain.Status
	}{
		{"hide", e.catalog.Hide, domain.StatusHidden},
		{"unhide", e.catalog.Unhide, domain.StatusActive},
		{"mark sold", e.catalog.MarkSold, domain.StatusSold},
	}
	for _, s := range steps {
		if got, err := s.do(ctx, seller, v.ID, locale.Vietnamese); err != nil || got.Status != s.want {
			t.Fatalf("%s: %+v %v", s.name, got, err)
		}
	}
	if err := e.catalog.Delete(ctx, seller, v.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
}

// An edit that adds another seller's photo, one never uploaded or one
// another listing holds is refused, and the listing keeps its content.
//
// UC-LST-02 E7.
func TestEditRefusesABadNewPhoto(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller := e.seller(t)
	v := e.active(t, seller)
	ticket, err := e.media.CreateUpload(ctx, seller, "image/jpeg", 1_000)
	if err != nil {
		t.Fatal(err)
	}
	for name, added := range map[string]uuid.UUID{
		"another seller's": e.photo(t, e.seller(t)),
		"never uploaded":   ticket.UploadID,
		"already used":     e.post(t, seller).Photos[0].UploadID,
	} {
		d := draft(v.Photos[0].UploadID, added)
		d.Title = "iPhone 13 zin"
		if _, err = e.catalog.Edit(ctx, seller, v.ID, d, locale.Vietnamese); !errors.Is(err, mediadomain.ErrInvalidUpload) {
			t.Errorf("%s: %v", name, err)
		}
	}
	got, err := e.catalog.Get(ctx, &seller, v.ID, locale.Vietnamese)
	if err != nil || got.Title != v.Title || got.Status != domain.StatusActive || len(got.Photos) != 1 {
		t.Fatalf("the listing changed: %+v %v", got, err)
	}
	if u, _ := mediarepo.NewUploads(e.db).Get(ctx, ticket.UploadID); u.Status() != mediadomain.StatusWaiting {
		t.Fatalf("the upload never put is %s", u.Status())
	}
}
