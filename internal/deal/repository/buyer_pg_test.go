package repository_test

import (
	"context"
	"maps"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/shopnexus/server/internal/account/accounttest"
	"github.com/shopnexus/server/internal/catalog/catalogtest"
	"github.com/shopnexus/server/internal/deal/domain"
	"github.com/shopnexus/server/internal/deal/repository"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// A buyer's figures count the orders requested since the cut and the
// failed ones among them; slots count pending and shipped orders whenever
// they were requested, and the buyer's open offers, not the seller's.
func TestBuyerOrders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	s := repository.NewDeals(db)
	buyer, seller := accounttest.New(t, db), accounttest.New(t, db)
	pendingDeal(t, db, s, buyer, seller)
	soldDeal(t, db, s, buyer, seller)
	failed := pendingDeal(t, db, s, buyer, seller)
	sent := domain.Shipment{Mode: domain.ModeManual, Carrier: domain.CarrierSPX, TrackingCode: "SPX2", Status: domain.ShipmentPendingPickup}
	if err := failed.Ship(domain.Seller, failed.Order().ID, sent, onSale, now); err != nil {
		t.Fatal(err)
	}
	if _, err := failed.ShipmentUpdated(failed.Order().ID, domain.ShipmentFailed, now); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, &failed, uuid.NewV7(), uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	old := pendingDeal(t, db, s, buyer, seller)
	if _, err := db.Exec(ctx, `UPDATE deal.orders SET requested_at = @at WHERE id = @id`,
		pgx.StrictNamedArgs{"id": old.Order().ID, "at": now.Add(-100 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	offered := inserted(t, db, s, catalogtest.Listing(t, db, seller), buyer, seller)
	countered := inserted(t, db, s, catalogtest.Listing(t, db, seller), buyer, seller)
	for _, d := range []*domain.Deal{&offered, &countered} {
		if err := d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := countered.Counter(domain.Seller, 1_200_000, onSale, now); err != nil {
		t.Fatal(err)
	}
	// The countered deal saves first, while the buyer still has a slot for
	// its offer.
	for _, d := range []*domain.Deal{&countered, &offered} {
		if err := s.Save(ctx, d, uuid.NewV7(), uuid.Nil()); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.BuyerOrders(ctx, buyer, now.Add(-domain.BuyerPeriod))
	if err != nil || got != (domain.BuyerOrders{Placed: 3, Failed: 1, Slots: 3}) {
		t.Fatalf("buyer: %+v %v", got, err)
	}
	if got, _ = s.BuyerOrders(ctx, seller, now.Add(-domain.BuyerPeriod)); got != (domain.BuyerOrders{}) {
		t.Fatalf("the seller bought nothing: %+v", got)
	}
	all, err := s.CountOrders(ctx, time.Time{})
	if want := map[domain.OrderStatus]int{domain.OrderPending: 2, domain.OrderCompleted: 1, domain.OrderFailed: 1}; err != nil ||
		!maps.Equal(all, want) {
		t.Fatalf("every order: %v %v", all, err)
	}
	recent, err := s.CountOrders(ctx, now.Add(-domain.BuyerPeriod))
	if want := map[domain.OrderStatus]int{domain.OrderPending: 1, domain.OrderCompleted: 1, domain.OrderFailed: 1}; err != nil ||
		!maps.Equal(recent, want) {
		t.Fatalf("recent orders: %v %v", recent, err)
	}
}

// A parcel the carrier lost is the buyer's order but not one they failed.
//
// UC-DEAL-05 E4 · UC-TRS-04.
func TestBuyerOrdersLeaveOutLostParcels(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	s := repository.NewDeals(db)
	buyer, seller := accounttest.New(t, db), accounttest.New(t, db)
	lost := pendingDeal(t, db, s, buyer, seller)
	sent := domain.Shipment{Mode: domain.ModeManual, Carrier: domain.CarrierSPX, TrackingCode: "SPX3", Status: domain.ShipmentPendingPickup}
	if err := lost.Ship(domain.Seller, lost.Order().ID, sent, onSale, now); err != nil {
		t.Fatal(err)
	}
	for i, st := range []domain.ShipmentStatus{domain.ShipmentInTransit, domain.ShipmentLost} {
		if _, err := lost.ShipmentUpdated(lost.Order().ID, st, now.Add(time.Duration(i+1)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Save(ctx, &lost, uuid.NewV7(), uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	got, err := s.BuyerOrders(ctx, buyer, now.Add(-domain.BuyerPeriod))
	if err != nil || got != (domain.BuyerOrders{Placed: 1}) {
		t.Fatalf("buyer: %+v %v", got, err)
	}
	d, err := s.Get(ctx, lost.ID())
	if o := d.Order(); err != nil || !o.Lost() {
		t.Fatalf("read back: %+v %v", o, err)
	}
}

func TestCountDeals(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewDeals(db)
	buyer, seller := accounttest.New(t, db), accounttest.New(t, db)
	inserted(t, db, s, catalogtest.Listing(t, db, seller), buyer, seller)
	pendingDeal(t, db, s, buyer, seller)
	soldDeal(t, db, s, buyer, seller)
	got, err := s.CountDeals(context.Background())
	if want := map[domain.Status]int{domain.StatusNegotiating: 1, domain.StatusAgreed: 1, domain.StatusSold: 1}; err != nil ||
		!maps.Equal(got, want) {
		t.Fatalf("%v %v", got, err)
	}
}
