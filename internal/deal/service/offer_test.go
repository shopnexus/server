package service_test

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	accountdomain "github.com/shopnexus/server/internal/account/domain"
	"github.com/shopnexus/server/internal/catalog/catalogtest"
	"github.com/shopnexus/server/internal/deal/domain"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// An offer ships to one of the buyer's own addresses, and takes one of the
// buyer's open COD slots.
//
// UC-DEAL-02 E11 · UC-DEAL-02 E12 · BR-DEAL-06.
func TestOfferRefusals(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller, buyer, other := e.person(t), e.person(t), e.person(t)
	v := e.open(t, buyer, catalogtest.Listing(t, e.db, seller))
	if _, err := e.deals.Offer(ctx, buyer, v.ID, 1_000_000, e.home(t, other)); !errors.Is(err, accountdomain.ErrAddressNotFound) {
		t.Fatalf("another person's address: %v", err)
	}
	if _, err := e.deals.Offer(ctx, seller, v.ID, 1_000_000, e.home(t, seller)); !errors.Is(err, domain.ErrMoveNotAllowed) {
		t.Fatalf("the seller offers: %v", err)
	}
	if _, err := e.deals.Counter(ctx, seller, v.ID, 1_200_000); !errors.Is(err, domain.ErrMoveNotAllowed) {
		t.Fatalf("a counter with no offer: %v", err)
	}
	if got := e.get(t, buyer, v.ID); len(got.Moves) != 0 {
		t.Fatalf("a refused offer moved the deal: %+v", got.Moves)
	}

	// Two open orders and one open offer fill the cap.
	e.pending(t, buyer, catalogtest.Listing(t, e.db, seller))
	e.pending(t, buyer, catalogtest.Listing(t, e.db, seller))
	must(t)(e.deals.Offer(ctx, buyer, v.ID, 1_000_000, e.home(t, buyer)))
	w := e.open(t, buyer, catalogtest.Listing(t, e.db, seller))
	if _, err := e.deals.Offer(ctx, buyer, w.ID, 1_000_000, e.home(t, buyer)); !errors.Is(err, domain.ErrCodLimit) {
		t.Fatalf("a fourth slot by offer: %v", err)
	}
	if _, err := e.deals.RequestCod(ctx, buyer, w.ID, 1_500_000, e.home(t, buyer), uuid.Nil()); !errors.Is(err, domain.ErrCodLimit) {
		t.Fatalf("a fourth slot by COD: %v", err)
	}
	// The seller's counter frees the offer's slot; the buyer's next offer
	// takes it again.
	must(t)(e.deals.Counter(ctx, seller, v.ID, 1_300_000))
	must(t)(e.deals.Offer(ctx, buyer, w.ID, 1_000_000, e.home(t, buyer)))
	if _, err := e.deals.Offer(ctx, buyer, v.ID, 1_100_000, e.home(t, buyer)); !errors.Is(err, domain.ErrCodLimit) {
		t.Fatalf("an offer under the counter at the cap: %v", err)
	}
	// The seller's accept at the cap opens the order in the offer's slot.
	if a, err := e.deals.Accept(ctx, seller, w.ID, 1_000_000, uuid.Nil()); err != nil || a.Order == nil {
		t.Fatalf("accept at the cap: %+v %v", a, err)
	}
}

// The seller's accept opens the order to the offer's address, with the
// seller's timeout; the buyer has nothing to accept. A repeated key
// answers the deal again; a refusal repeats as it was.
//
// UC-DEAL-02 E7, E9 · UC-DEAL-06 A1 · NFR-IDEM-01.
func TestAcceptOpensTheOrder(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller, buyer := e.person(t), e.person(t)
	v := e.open(t, buyer, catalogtest.Listing(t, e.db, seller))
	must(t)(e.deals.Offer(ctx, buyer, v.ID, 1_000_000, e.home(t, buyer)))
	if _, err := e.deals.Accept(ctx, buyer, v.ID, 1_000_000, uuid.Nil()); !errors.Is(err, domain.ErrMoveNotAllowed) {
		t.Fatalf("the buyer accepts: %v", err)
	}
	stale := uuid.NewV7()
	for range 2 {
		if _, err := e.deals.Accept(ctx, seller, v.ID, 900_000, stale); !errors.Is(err, domain.ErrPriceChanged) {
			t.Fatalf("a price the seller did not see: %v", err)
		}
	}
	key := uuid.NewV7()
	a, err := e.deals.Accept(ctx, seller, v.ID, 1_000_000, key)
	if err != nil {
		t.Fatal(err)
	}
	o := a.Order
	if a.Status != domain.StatusAgreed || o == nil || o.Status != domain.OrderPending || o.Price != 1_000_000 ||
		o.Recipient.Phone == "" || o.Recipient.Commune == "" || o.DueAt == nil ||
		!o.DueAt.Equal(o.RequestedAt.Add(domain.OrderWaits.Seller)) {
		t.Fatalf("%+v %+v", a, o)
	}
	again, err := e.deals.Accept(ctx, seller, v.ID, 1_000_000, key)
	if err != nil || again.Order == nil || again.Order.ID != o.ID || len(again.Moves) != len(a.Moves) {
		t.Fatalf("repeated accept: %+v %v", again, err)
	}
	if _, err = e.deals.Accept(ctx, seller, v.ID, 1_000_000, uuid.NewV7()); !errors.Is(err, domain.ErrMoveNotAllowed) {
		t.Fatalf("a second accept: %v", err)
	}
	if b := e.get(t, buyer, v.ID); b.Order == nil || b.Order.ID != o.ID || b.Order.Recipient.Street == "" {
		t.Fatalf("the buyer reads: %+v", b.Order)
	}
}

// An open price expires once, Waits.Offer after it was made; a timer for
// an older price leaves a newer one alone.
//
// UC-DEAL-02 A3.
func TestExpireOffer(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seller, buyer := e.person(t), e.person(t)
	v := e.open(t, buyer, catalogtest.Listing(t, e.db, seller))
	must(t)(e.deals.Offer(ctx, buyer, v.ID, 1_000_000, e.home(t, buyer)))
	moves, err := e.repo.Moves(ctx, []uuid.UUID{v.ID})
	if err != nil || len(moves[v.ID]) != 1 {
		t.Fatalf("%+v %v", moves, err)
	}
	offer := moves[v.ID][0]
	waits, err := e.deals.OfferWaits(ctx, v.ID, []uuid.UUID{offer.ID})
	if err != nil || len(waits) != 1 || waits[0].MoveID != offer.ID || !waits[0].At.Equal(offer.At) ||
		waits[0].Wait <= domain.OrderWaits.Offer-time.Minute || waits[0].Wait > domain.OrderWaits.Offer {
		t.Fatalf("waits: %+v %v", waits, err)
	}
	if err = e.deals.ExpireOffer(ctx, v.ID, offer.At.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := e.get(t, buyer, v.ID); got.OpenPrice == nil {
		t.Fatal("another price's timer expired the offer")
	}
	for range 2 {
		if err = e.deals.ExpireOffer(ctx, v.ID, offer.At); err != nil {
			t.Fatal(err)
		}
	}
	got := e.get(t, seller, v.ID)
	if got.OpenPrice != nil || len(got.Moves) != 2 || got.Moves[1].Kind != domain.MoveOfferExpired || got.Moves[1].By != domain.System {
		t.Fatalf("%+v", got)
	}
	if k := pgtest.EventKinds(t, e.db, v.ID); len(k) != 2 {
		t.Fatalf("events %v", k)
	}
	if err = e.deals.ExpireOffer(ctx, uuid.NewV7(), offer.At); err != nil {
		t.Fatalf("an unknown deal: %v", err)
	}
	// A move that is no offer or counter waits for nothing.
	moves, _ = e.repo.Moves(ctx, []uuid.UUID{v.ID})
	if waits, err = e.deals.OfferWaits(ctx, v.ID, []uuid.UUID{moves[v.ID][1].ID}); err != nil || len(waits) != 0 {
		t.Fatalf("the expiry waits: %+v %v", waits, err)
	}
}
