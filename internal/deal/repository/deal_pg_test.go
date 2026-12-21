package repository_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/account/accounttest"
	"github.com/shopnexus/server/internal/catalog/catalogtest"
	"github.com/shopnexus/server/internal/chat/chattest"
	"github.com/shopnexus/server/internal/deal/domain"
	"github.com/shopnexus/server/internal/deal/repository"
	"github.com/shopnexus/server/internal/platform/events"
	"github.com/shopnexus/server/internal/platform/page"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

var now = time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)

var onSale = domain.Listing{Price: 1_500_000, AllowOffers: true, Status: domain.ListingActive}

// inserted opens buyer's deal on listing, in the pair's conversation, and
// stores it.
func inserted(t *testing.T, db *pgxpool.Pool, s repository.Deals, listing, buyer, seller uuid.UUID) domain.Deal {
	t.Helper()
	d := domain.Open(uuid.NewV7(), chattest.Pair(t, db, buyer, seller), listing, buyer, seller, now)
	if ok, err := s.Insert(context.Background(), d); err != nil || !ok {
		t.Fatalf("insert: %v %v", ok, err)
	}
	return d
}

func moved(id uuid.UUID) events.Event {
	return events.Event{ID: uuid.NewV7(), Kind: events.DealMoved, SubjectID: id, OccurredAt: now}
}

func TestInsertFindGet(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewDeals(db)
	ctx := context.Background()
	seller, buyer := accounttest.New(t, db), accounttest.New(t, db)
	listing := catalogtest.Listing(t, db, seller)
	d := inserted(t, db, s, listing, buyer, seller)
	again, err := s.Insert(ctx, domain.Open(uuid.NewV7(), d.ConversationID(), listing, buyer, seller, now))
	if err != nil || again {
		t.Fatalf("second deal of the pair: %v %v", again, err)
	}
	found, err := s.Find(ctx, listing, buyer)
	if err != nil || found.ID() != d.ID() {
		t.Fatalf("find: %v %v", found.ID(), err)
	}
	got, err := s.Get(ctx, d.ID())
	if err != nil || got.Status() != domain.StatusNegotiating || got.OpenPrice() != nil || got.SellerID() != seller {
		t.Fatalf("get: %+v %v", got.State(), err)
	}
	if _, err = s.Get(ctx, uuid.NewV7()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	if _, err = s.Find(ctx, listing, accounttest.New(t, db)); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("another buyer: %v", err)
	}
}

func TestSaveWritesMovesAndEvent(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewDeals(db)
	ctx := context.Background()
	seller, buyer := accounttest.New(t, db), accounttest.New(t, db)
	d := inserted(t, db, s, catalogtest.Listing(t, db, seller), buyer, seller)
	if err := d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, &d, uuid.NewV7(), uuid.Nil(), moved(d.ID())); err != nil {
		t.Fatal(err)
	}
	stored, err := s.Moves(ctx, []uuid.UUID{d.ID()})
	if err != nil || len(stored[d.ID()]) != 1 {
		t.Fatalf("moves: %+v %v", stored, err)
	}
	offer := stored[d.ID()][0].ID
	var carried []string
	if err = db.QueryRow(ctx, `SELECT ARRAY(SELECT jsonb_array_elements_text(payload->'moves')) FROM platform.events
WHERE subject_id = @id AND kind = 'deal.moved'`, pgx.StrictNamedArgs{"id": d.ID()}).Scan(&carried); err != nil ||
		len(carried) != 1 || carried[0] != offer.String() {
		t.Fatalf("deal.moved carries the moves: %v %v", carried, err)
	}
	got, err := s.Get(ctx, d.ID())
	if err != nil {
		t.Fatal(err)
	}
	if o := got.OpenPrice(); o == nil || o.By != domain.Buyer || o.Amount != 1_000_000 || got.State().ListedPrice != 1_500_000 ||
		o.To == nil || *o.To != recipient {
		t.Fatalf("%+v", got.State())
	}
	moves, err := s.Moves(ctx, []uuid.UUID{d.ID()})
	if err != nil {
		t.Fatal(err)
	}
	if m := moves[d.ID()]; len(m) != 1 || m[0].Kind != domain.MoveOffer || m[0].By != domain.Buyer || m[0].Amount != 1_000_000 {
		t.Fatalf("%+v", moves)
	}
	var n int
	if err = db.QueryRow(ctx, `SELECT count(*) FROM platform.events WHERE subject_id = @id AND kind = 'deal.moved'`,
		pgx.StrictNamedArgs{"id": d.ID()}).Scan(&n); err != nil || n != 1 {
		t.Fatalf("events: %d %v", n, err)
	}

	order := uuid.NewV7()
	if err = got.Accept(domain.Seller, order, 1_000_000, onSale, now); err != nil {
		t.Fatal(err)
	}
	if err = s.Save(ctx, &got, uuid.NewV7(), uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	agreed, err := s.Get(ctx, d.ID())
	if err != nil || agreed.Status() != domain.StatusAgreed || agreed.AgreedPrice() != 1_000_000 ||
		agreed.AgreedAt() == nil || agreed.OpenPrice() != nil || agreed.Order() == nil || agreed.Order().ID != order ||
		agreed.Order().Recipient != recipient {
		t.Fatalf("%+v %v", agreed.State(), err)
	}
	// The offer's copy of the address goes with the open price.
	var kept int
	if err = db.QueryRow(ctx, `SELECT count(*) FROM deal.deals WHERE id = @id AND num_nonnulls(open_recipient_name,
open_recipient_phone, open_recipient_street, open_recipient_commune, open_recipient_kind) > 0`,
		pgx.StrictNamedArgs{"id": d.ID()}).Scan(&kept); err != nil || kept != 0 {
		t.Fatalf("the address stays: %d %v", kept, err)
	}
	if err = agreed.CancelPendingOrder(domain.Seller, order, now); err != nil {
		t.Fatal(err)
	}
	if err = s.Save(ctx, &agreed, uuid.NewV7(), uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	cancelled, err := s.Get(ctx, d.ID())
	if err != nil || cancelled.Status() != domain.StatusNegotiating || cancelled.AgreedAt() != nil {
		t.Fatalf("%+v %v", cancelled.State(), err)
	}
	moves, err = s.Moves(ctx, []uuid.UUID{d.ID()})
	if m := moves[d.ID()]; err != nil || len(m) != 3 || m[1].Kind != domain.MoveAccept || m[1].OrderID == nil ||
		*m[1].OrderID != order || m[2].Kind != domain.MoveOrderCancelled {
		t.Fatalf("%+v %v", moves, err)
	}
}

func TestSaveRefusesAStaleDeal(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewDeals(db)
	ctx := context.Background()
	seller, buyer := accounttest.New(t, db), accounttest.New(t, db)
	d := inserted(t, db, s, catalogtest.Listing(t, db, seller), buyer, seller)
	first, err := s.Get(ctx, d.ID())
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Get(ctx, d.ID())
	if err != nil {
		t.Fatal(err)
	}
	if err = first.Offer(domain.Buyer, 1_000_000, recipient, onSale, now); err != nil {
		t.Fatal(err)
	}
	if err = s.Save(ctx, &first, uuid.NewV7(), uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	if err = second.Offer(domain.Buyer, 1_100_000, recipient, onSale, now); err != nil {
		t.Fatal(err)
	}
	if err = s.Save(ctx, &second, uuid.NewV7(), uuid.Nil()); !errors.Is(err, repository.ErrConflict) {
		t.Fatalf("stale save: %v", err)
	}
	moves, err := s.Moves(ctx, []uuid.UUID{d.ID()})
	if err != nil || len(moves[d.ID()]) != 1 {
		t.Fatalf("%+v %v", moves, err)
	}
}

func TestListByPartyAndOfListing(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewDeals(db)
	ctx := context.Background()
	seller, buyer1, buyer2 := accounttest.New(t, db), accounttest.New(t, db), accounttest.New(t, db)
	listing1, listing2 := catalogtest.Listing(t, db, seller), catalogtest.Listing(t, db, seller)
	a := inserted(t, db, s, listing1, buyer1, seller)
	b := inserted(t, db, s, listing1, buyer2, seller)
	c := inserted(t, db, s, listing2, buyer1, seller)

	ids := func(ds []domain.Deal) []uuid.UUID {
		out := make([]uuid.UUID, 0, len(ds))
		for i := range ds {
			out = append(out, ds[i].ID())
		}
		return out
	}
	got, err := s.ListByParty(ctx, seller, domain.Seller, page.Request{Limit: 1})
	if err != nil || len(got) != 2 || got[0].ID() != c.ID() || got[1].ID() != b.ID() {
		t.Fatalf("seller: %v %v", ids(got), err)
	}
	got, err = s.ListByParty(ctx, buyer1, domain.Buyer, page.Request{})
	if err != nil || len(got) != 2 || got[0].ID() != c.ID() || got[1].ID() != a.ID() {
		t.Fatalf("buyer: %v %v", ids(got), err)
	}
	got, err = s.ListByParty(ctx, buyer1, domain.Seller, page.Request{})
	if err != nil || len(got) != 0 {
		t.Fatalf("buyer as seller: %v %v", ids(got), err)
	}
	got, err = s.OfListing(ctx, listing1)
	if err != nil || len(got) != 2 || got[0].ID() != a.ID() || got[1].ID() != b.ID() {
		t.Fatalf("of listing: %v %v", ids(got), err)
	}
}

// pendingDeal stores a deal on a new listing of seller's whose buyer
// ordered at the listed price.
func pendingDeal(t *testing.T, db *pgxpool.Pool, s repository.Deals, buyer, seller uuid.UUID) domain.Deal {
	t.Helper()
	d := inserted(t, db, s, catalogtest.Listing(t, db, seller), buyer, seller)
	if err := d.RequestCod(domain.Buyer, uuid.NewV7(), 1_500_000, recipient, onSale, now); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(context.Background(), &d, uuid.NewV7(), uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	return d
}

var recipient = domain.Recipient{
	Name: "Hân", Phone: "+84912345678", Street: "12 Lý Thường Kiệt", CommuneCode: "00004", Kind: domain.AddressWork,
}

func TestOrderRoundTrip(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewDeals(db)
	ctx := context.Background()
	seller, buyer := accounttest.New(t, db), accounttest.New(t, db)
	d := pendingDeal(t, db, s, buyer, seller)
	got, err := s.Get(ctx, d.ID())
	if err != nil {
		t.Fatal(err)
	}
	o := got.Order()
	if o == nil || o.Status != domain.OrderPending || !strings.HasPrefix(o.Code, "SN-") || o.Recipient.Name != "Hân" ||
		o.Recipient.Kind != domain.AddressWork || o.Price != 1_500_000 || o.RequestedAt.IsZero() || o.Shipment != nil {
		t.Fatalf("%+v", o)
	}
	sent := domain.Shipment{Mode: domain.ModeManual, Carrier: domain.CarrierGHN, TrackingCode: "GHN1", Status: domain.ShipmentPendingPickup}
	if err = got.Ship(domain.Seller, o.ID, sent, onSale, now); err != nil {
		t.Fatal(err)
	}
	if err = s.Save(ctx, &got, uuid.NewV7(), uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	if got, err = s.Get(ctx, d.ID()); err != nil || got.Order().Shipment == nil || *got.Order().Shipment != sent ||
		got.Order().ShippedAt == nil || got.Order().Code != o.Code {
		t.Fatalf("%+v %v", got.Order(), err)
	}
	for _, c := range []struct {
		account uuid.UUID
		as      domain.Party
	}{{buyer, domain.Buyer}, {seller, domain.Seller}} {
		rows, listErr := s.ListOrders(ctx, c.account, c.as, page.Request{})
		if listErr != nil || len(rows) != 1 || rows[0].DealID != d.ID() || rows[0].ListingID != d.ListingID() ||
			rows[0].Order.Status != domain.OrderShipped || rows[0].Order.Shipment == nil {
			t.Fatalf("%s: %+v %v", c.as, rows, listErr)
		}
	}
	if _, err = got.ShipmentUpdated(o.ID, domain.ShipmentDelivered, now); err != nil {
		t.Fatal(err)
	}
	if err = s.Save(ctx, &got, uuid.NewV7(), uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	if got, err = s.Get(ctx, d.ID()); err != nil || got.Order().Shipment.Status != domain.ShipmentDelivered ||
		got.Order().Shipment.DeliveredAt == nil || !got.Order().Shipment.DeliveredAt.Equal(now) || got.Order().Shipment.Fee != nil {
		t.Fatalf("%+v %v", got.Order().Shipment, err)
	}
	if err = got.ConfirmReceipt(domain.Buyer, o.ID, now); err != nil {
		t.Fatal(err)
	}
	if err = s.Save(ctx, &got, uuid.NewV7(), uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	if got, err = s.Get(ctx, d.ID()); err != nil || got.Status() != domain.StatusSold || got.AgreedPrice() != 1_500_000 ||
		got.Order().Status != domain.OrderCompleted {
		t.Fatalf("%+v %v", got.State(), err)
	}
}

func TestSaveTwiceWritesOnce(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewDeals(db)
	ctx := context.Background()
	seller, buyer := accounttest.New(t, db), accounttest.New(t, db)
	d := inserted(t, db, s, catalogtest.Listing(t, db, seller), buyer, seller)
	before := d.State()
	writeID, key := uuid.NewV7(), uuid.NewV7()
	for range 2 {
		again := domain.RestoreDeal(before)
		if err := again.Offer(domain.Buyer, 1_000_000, recipient, onSale, now); err != nil {
			t.Fatal(err)
		}
		if err := s.Save(ctx, &again, writeID, key, moved(d.ID())); err != nil {
			t.Fatal(err)
		}
	}
	moves, err := s.Moves(ctx, []uuid.UUID{d.ID()})
	if err != nil || len(moves[d.ID()]) != 1 {
		t.Fatalf("%+v %v", moves, err)
	}
	if ok, movedErr := s.Moved(ctx, d.ID(), domain.Buyer, key); !ok || movedErr != nil {
		t.Fatalf("the key's move: %v %v", ok, movedErr)
	}
	if ok, movedErr := s.Moved(ctx, d.ID(), domain.Seller, key); ok || movedErr != nil {
		t.Fatalf("the other party's key: %v %v", ok, movedErr)
	}
	var n int
	if err = db.QueryRow(ctx, `SELECT count(*) FROM platform.events WHERE subject_id = @id`, pgx.StrictNamedArgs{"id": d.ID()}).Scan(&n); err != nil || n != 1 {
		t.Fatalf("events: %d %v", n, err)
	}
}

func TestCodLimitHoldsUnderRace(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewDeals(db)
	ctx := context.Background()
	seller, buyer := accounttest.New(t, db), accounttest.New(t, db)
	for range domain.MaxOpenOrders - 1 {
		pendingDeal(t, db, s, buyer, seller)
	}
	race := func() []error {
		ds := make([]domain.Deal, 2)
		for i := range ds {
			ds[i] = inserted(t, db, s, catalogtest.Listing(t, db, seller), buyer, seller)
			if err := ds[i].RequestCod(domain.Buyer, uuid.NewV7(), 1_500_000, recipient, onSale, now); err != nil {
				t.Fatal(err)
			}
		}
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i := range ds {
			wg.Go(func() { errs[i] = s.Save(ctx, &ds[i], uuid.NewV7(), uuid.Nil()) })
		}
		wg.Wait()
		return errs
	}
	errs := race()
	if ok := (errs[0] == nil) != (errs[1] == nil); !ok {
		t.Fatalf("at 2 open orders, two requests: %v", errs)
	}
	for _, err := range race() {
		if !errors.Is(err, domain.ErrCodLimit) {
			t.Fatalf("at 3 open orders: %v", err)
		}
	}
}

// Open offers count with open orders; a save that takes no slot, such as
// the seller's accept, is never refused.
//
// UC-DEAL-02 E12 · UC-DEAL-03 E3 · BR-DEAL-06.
func TestCodLimitCountsOffers(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewDeals(db)
	ctx := context.Background()
	seller, buyer := accounttest.New(t, db), accounttest.New(t, db)
	offer := func() domain.Deal {
		t.Helper()
		d := inserted(t, db, s, catalogtest.Listing(t, db, seller), buyer, seller)
		if err := d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now); err != nil {
			t.Fatal(err)
		}
		return d
	}
	pendingDeal(t, db, s, buyer, seller)
	first, second := offer(), offer()
	for _, d := range []*domain.Deal{&first, &second} {
		if err := s.Save(ctx, d, uuid.NewV7(), uuid.Nil()); err != nil {
			t.Fatal(err)
		}
	}
	third := offer()
	if err := s.Save(ctx, &third, uuid.NewV7(), uuid.Nil()); !errors.Is(err, domain.ErrCodLimit) {
		t.Fatalf("a fourth slot: %v", err)
	}
	// The order on an offered deal takes the offer's slot.
	if err := first.RequestCod(domain.Buyer, uuid.NewV7(), 1_500_000, recipient, onSale, now); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, &first, uuid.NewV7(), uuid.Nil()); err != nil {
		t.Fatalf("order over the buyer's own offer: %v", err)
	}
	if err := second.Accept(domain.Seller, uuid.NewV7(), 1_000_000, onSale, now); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, &second, uuid.NewV7(), uuid.Nil()); err != nil {
		t.Fatalf("accept at the cap: %v", err)
	}
	got, err := s.BuyerOrders(ctx, buyer, now.Add(-domain.BuyerPeriod))
	if err != nil || got.Slots != 3 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestOneShippedOrderPerListing(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewDeals(db)
	ctx := context.Background()
	seller := accounttest.New(t, db)
	listing := catalogtest.Listing(t, db, seller)
	sent := domain.Shipment{Mode: domain.ModeManual, Carrier: domain.CarrierGHN, TrackingCode: "GHN1", Fee: new(int64(20_000)), Status: domain.ShipmentPendingPickup}
	var err error
	results := make([]error, 0, 2)
	for range 2 {
		d := inserted(t, db, s, listing, accounttest.New(t, db), seller)
		if err = d.RequestCod(domain.Buyer, uuid.NewV7(), 1_500_000, recipient, onSale, now); err != nil {
			t.Fatal(err)
		}
		if err = s.Save(ctx, &d, uuid.NewV7(), uuid.Nil()); err != nil {
			t.Fatal(err)
		}
		if err = d.Ship(domain.Seller, d.Order().ID, sent, onSale, now); err != nil {
			t.Fatal(err)
		}
		results = append(results, s.Save(ctx, &d, uuid.NewV7(), uuid.Nil()))
	}
	// orders_shipped_per_listing: the second ship lost a race, not a fault.
	if results[0] != nil || !errors.Is(results[1], repository.ErrConflict) {
		t.Fatalf("%v", results)
	}
}

func TestOrderByID(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewDeals(db)
	ctx := context.Background()
	seller, buyer := accounttest.New(t, db), accounttest.New(t, db)
	d := pendingDeal(t, db, s, buyer, seller)
	row, err := s.Order(ctx, d.Order().ID)
	if err != nil || row.DealID != d.ID() || row.BuyerID != buyer || row.SellerID != seller || row.Order.Status != domain.OrderPending {
		t.Fatalf("%+v %v", row, err)
	}
	if _, err = s.Order(ctx, uuid.NewV7()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestOrdersWithCode(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewDeals(db)
	ctx := context.Background()
	seller := accounttest.New(t, db)
	ship := func(code string) domain.Deal {
		t.Helper()
		d := pendingDeal(t, db, s, accounttest.New(t, db), seller)
		sent := domain.Shipment{Mode: domain.ModeManual, Carrier: domain.CarrierSPX, TrackingCode: code, Status: domain.ShipmentPendingPickup}
		if err := d.Ship(domain.Seller, d.Order().ID, sent, onSale, now); err != nil {
			t.Fatal(err)
		}
		if err := s.Save(ctx, &d, uuid.NewV7(), uuid.Nil()); err != nil {
			t.Fatal(err)
		}
		return d
	}
	// Two items in one parcel: two orders, one code.
	a, b := ship("SPX-ONE"), ship("SPX-ONE")
	ship("SPX-TWO")
	pendingDeal(t, db, s, accounttest.New(t, db), seller)
	rows, err := s.OrdersWithCode(ctx, "spx", "SPX-ONE")
	if err != nil || len(rows) != 2 || rows[0].DealID != a.ID() || rows[1].DealID != b.ID() ||
		rows[0].Order.Shipment == nil || rows[0].Order.Shipment.TrackingCode != "SPX-ONE" {
		t.Fatalf("%+v %v", rows, err)
	}
	if rows, err = s.OrdersWithCode(ctx, "spx", "SPX-NONE"); err != nil || len(rows) != 0 {
		t.Fatalf("an unknown code: %+v %v", rows, err)
	}
}

// A save that ships at a shop checks, under the carrier account's lock,
// that the seller still links that shop there; the shop and the step's
// time come back with the order.
func TestSaveShipsOnlyAtALinkedShop(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewDeals(db)
	ctx := context.Background()
	seller, buyer := accounttest.New(t, db), accounttest.New(t, db)
	link := func(shop string) {
		t.Helper()
		if _, err := db.Exec(ctx, `INSERT INTO shipping.carrier_accounts (account_id, carrier, shop_code, token, linked_at)
VALUES (@seller, 'ghtk', @shop, '\x01', now())
ON CONFLICT (account_id, carrier) DO UPDATE SET shop_code = EXCLUDED.shop_code`,
			pgx.StrictNamedArgs{"seller": seller, "shop": shop}); err != nil {
			t.Fatal(err)
		}
	}
	ship := func() (domain.Deal, error) {
		t.Helper()
		d := pendingDeal(t, db, s, buyer, seller)
		sh := domain.Shipment{Mode: domain.ModeLinked, Carrier: domain.CarrierGHTK, TrackingCode: "GHTK-" + uuid.NewV7().String(), ShopCode: "S1"}
		if err := d.Ship(domain.Seller, d.Order().ID, sh, onSale, now); err != nil {
			t.Fatal(err)
		}
		err := s.Save(ctx, &d, uuid.NewV7(), uuid.Nil())
		return d, err
	}
	if _, err := ship(); !errors.Is(err, repository.ErrAccountChanged) {
		t.Fatalf("no account: %v", err)
	}
	link("S2")
	if _, err := ship(); !errors.Is(err, repository.ErrAccountChanged) {
		t.Fatalf("another shop: %v", err)
	}
	link("S1")
	d, err := ship()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.ShipmentReported(d.Order().ID, domain.ShipmentInTransit, now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
	// A later save of the shipped order checks nothing more.
	link("S2")
	if err = s.Save(ctx, &d, uuid.NewV7(), uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, d.ID())
	if sh := got.Order().Shipment; err != nil || sh.ShopCode != "S1" || sh.StatusAt == nil || !sh.StatusAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("%+v %v", sh, err)
	}
}
