package domain_test

import (
	"errors"
	"slices"
	"testing"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/deal/domain"
	"github.com/shopnexus/server/internal/platform/apperr"
)

var now = time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)

// onSale is an active listing at 1,500,000 đ that takes offers.
var onSale = domain.Listing{Price: 1_500_000, AllowOffers: true, Status: domain.ListingActive}

func newDeal() domain.Deal {
	return domain.Open(uuid.NewV7(), uuid.NewV7(), uuid.NewV7(), uuid.NewV7(), uuid.NewV7(), now)
}

func kinds(d *domain.Deal) []domain.MoveKind {
	out := make([]domain.MoveKind, 0, len(d.Pending()))
	for _, m := range d.Pending() {
		out = append(out, m.Kind)
	}
	return out
}

// must fails t on an error from a setup move.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// The seller's accept opens the order at the offer, to the address the
// offer copied.
//
// UC-DEAL-02 · BR-DEAL-06.
func TestOfferCounterAccept(t *testing.T) {
	t.Parallel()
	d := newDeal()
	must(t, d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now))
	if o := d.OpenPrice(); o == nil || o.To == nil || *o.To != recipient {
		t.Fatalf("the offer keeps no address: %+v", o)
	}
	must(t, d.Counter(domain.Seller, 1_300_000, onSale, now))
	if o := d.OpenPrice(); o == nil || o.To != nil {
		t.Fatalf("the counter keeps the offer's address: %+v", o)
	}
	must(t, d.Decline(domain.Buyer, now))
	must(t, d.Offer(domain.Buyer, 1_100_000, recipient, onSale, now))
	id := uuid.NewV7()
	must(t, d.Accept(domain.Seller, id, 1_100_000, onSale, later))
	if d.Status() != domain.StatusAgreed || d.AgreedPrice() != 1_100_000 || d.AgreedAt() == nil || d.OpenPrice() != nil {
		t.Fatalf("%+v", d.State())
	}
	if o := d.Order(); o == nil || o.ID != id || o.Status != domain.OrderPending || o.Price != 1_100_000 ||
		o.Recipient != recipient || !o.RequestedAt.Equal(later) {
		t.Fatalf("%+v", o)
	}
	want := []domain.MoveKind{domain.MoveOffer, domain.MoveCounter, domain.MoveDecline, domain.MoveOffer, domain.MoveAccept}
	if !slices.Equal(kinds(&d), want) {
		t.Fatalf("%v", kinds(&d))
	}
	if m := last(&d); m.By != domain.Seller || m.Amount != 1_100_000 || m.OrderID == nil || *m.OrderID != id {
		t.Fatalf("%+v", m)
	}
	d.Saved(uuid.NewV7())
	if len(d.Pending()) != 0 {
		t.Fatal("Saved keeps the pending moves")
	}
}

// UC-DEAL-02 E9.
func TestMoveRules(t *testing.T) {
	t.Parallel()
	noOffers := domain.Listing{Price: 1_500_000, Status: domain.ListingActive}
	hidden := domain.Listing{Price: 1_500_000, AllowOffers: true, Status: domain.ListingHidden}
	offered := func(t *testing.T, d *domain.Deal) {
		t.Helper()
		must(t, d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now))
	}
	countered := func(t *testing.T, d *domain.Deal) {
		t.Helper()
		offered(t, d)
		must(t, d.Counter(domain.Seller, 1_300_000, onSale, now))
	}
	agreed := func(t *testing.T, d *domain.Deal) {
		t.Helper()
		offered(t, d)
		must(t, d.Accept(domain.Seller, uuid.NewV7(), 1_000_000, onSale, now))
	}
	addressless := func(t *testing.T, d *domain.Deal) {
		t.Helper()
		st := d.State()
		st.Open = &domain.OpenPrice{By: domain.Buyer, Amount: 1_000_000, At: now}
		st.ListedPrice = onSale.Price
		*d = domain.RestoreDeal(st)
	}
	none := func(*testing.T, *domain.Deal) {}
	cases := []struct {
		name  string
		setup func(*testing.T, *domain.Deal)
		move  func(*domain.Deal) error
		want  error
	}{
		{"the seller counters first", none, func(d *domain.Deal) error { return d.Counter(domain.Seller, 1_200_000, onSale, now) }, domain.ErrMoveNotAllowed},
		{"the seller offers", offered, func(d *domain.Deal) error { return d.Offer(domain.Seller, 1_200_000, recipient, onSale, now) }, domain.ErrMoveNotAllowed},
		{"the buyer counters", countered, func(d *domain.Deal) error { return d.Counter(domain.Buyer, 1_100_000, onSale, now) }, domain.ErrMoveNotAllowed},
		{"the buyer offers twice", offered, func(d *domain.Deal) error { return d.Offer(domain.Buyer, 1_100_000, recipient, onSale, now) }, domain.ErrMoveNotAllowed},
		{"the seller counters twice", countered, func(d *domain.Deal) error { return d.Counter(domain.Seller, 1_400_000, onSale, now) }, domain.ErrMoveNotAllowed},
		{"the buyer accepts their own offer", offered, func(d *domain.Deal) error { return d.Accept(domain.Buyer, uuid.NewV7(), 1_000_000, onSale, now) }, domain.ErrMoveNotAllowed},
		{"the seller accepts with no offer", none, func(d *domain.Deal) error { return d.Accept(domain.Seller, uuid.NewV7(), 1_500_000, onSale, now) }, domain.ErrMoveNotAllowed},
		{"the seller accepts their own counter", countered, func(d *domain.Deal) error { return d.Accept(domain.Seller, uuid.NewV7(), 1_300_000, onSale, now) }, domain.ErrMoveNotAllowed},
		{"the seller accepts a stale offer", offered, func(d *domain.Deal) error { return d.Accept(domain.Seller, uuid.NewV7(), 900_000, onSale, now) }, domain.ErrPriceChanged},
		{"the seller accepts an offer without an address", addressless, func(d *domain.Deal) error {
			return d.Accept(domain.Seller, uuid.NewV7(), 1_000_000, onSale, now)
		}, domain.ErrMoveNotAllowed},
		{"the buyer accepts the seller's counter", countered, func(d *domain.Deal) error {
			return d.Accept(domain.Buyer, uuid.NewV7(), 1_300_000, onSale, now)
		}, domain.ErrMoveNotAllowed},
		{"the buyer accepts the listed price", none, func(d *domain.Deal) error { return d.Accept(domain.Buyer, uuid.NewV7(), 1_500_000, onSale, now) }, domain.ErrMoveNotAllowed},
		{"the buyer accepts the listed price over their offer", offered, func(d *domain.Deal) error { return d.Accept(domain.Buyer, uuid.NewV7(), 1_500_000, onSale, now) }, domain.ErrMoveNotAllowed},
		{"the buyer declines their own offer", offered, func(d *domain.Deal) error { return d.Decline(domain.Buyer, now) }, domain.ErrMoveNotAllowed},
		{"decline with nothing open", none, func(d *domain.Deal) error { return d.Decline(domain.Seller, now) }, domain.ErrMoveNotAllowed},
		{"the seller withdraws the buyer's offer", offered, func(d *domain.Deal) error { return d.Withdraw(domain.Seller, now) }, domain.ErrMoveNotAllowed},
		{"cancel an order while negotiating", offered, func(d *domain.Deal) error { return d.CancelPendingOrder(domain.Buyer, uuid.NewV7(), now) }, domain.ErrMoveNotAllowed},
		{"expire with nothing open", none, func(d *domain.Deal) error { return d.OfferExpired(now, later) }, domain.ErrMoveNotAllowed},
		{"expire a newer offer", offered, func(d *domain.Deal) error { return d.OfferExpired(now.Add(-time.Minute), later) }, domain.ErrMoveNotAllowed},
		{"offer after agreeing", agreed, func(d *domain.Deal) error { return d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now) }, domain.ErrMoveNotAllowed},
		{"accept after agreeing", agreed, func(d *domain.Deal) error { return d.Accept(domain.Seller, uuid.NewV7(), 1_000_000, onSale, now) }, domain.ErrMoveNotAllowed},
		{"offer on a listing without offers", none, func(d *domain.Deal) error { return d.Offer(domain.Buyer, 1_000_000, recipient, noOffers, now) }, domain.ErrMoveNotAllowed},
		{"offer on a hidden listing", none, func(d *domain.Deal) error { return d.Offer(domain.Buyer, 1_000_000, recipient, hidden, now) }, domain.ErrListingUnavailable},
		{"accept on a hidden listing", offered, func(d *domain.Deal) error { return d.Accept(domain.Seller, uuid.NewV7(), 1_000_000, hidden, now) }, domain.ErrListingUnavailable},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := newDeal()
			c.setup(t, &d)
			before := len(d.Pending())
			if err := c.move(&d); !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
			if len(d.Pending()) != before {
				t.Fatal("a refused move was recorded")
			}
		})
	}
}

func TestAllowedMoves(t *testing.T) {
	t.Parallel()
	d := newDeal()
	must(t, d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now))
	must(t, d.Withdraw(domain.Buyer, now))
	must(t, d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now))
	must(t, d.Decline(domain.Seller, now))
	must(t, d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now))
	must(t, d.Counter(domain.Seller, 1_300_000, onSale, now))
	must(t, d.Decline(domain.Buyer, now))
	must(t, d.Offer(domain.Buyer, 1_100_000, recipient, onSale, now))
	must(t, d.Accept(domain.Seller, uuid.NewV7(), 1_100_000, onSale, now))
	must(t, d.CancelPendingOrder(domain.Seller, d.Order().ID, now))
	if d.Status() != domain.StatusNegotiating || d.AgreedPrice() != 0 || d.AgreedAt() != nil || d.OpenPrice() != nil {
		t.Fatalf("%+v", d.State())
	}
	// The buyer takes the listed price by ordering, offers or not.
	fixed := newDeal()
	must(t, fixed.RequestCod(domain.Buyer, uuid.NewV7(), 1_500_000, recipient, domain.Listing{Price: 1_500_000, Status: domain.ListingActive}, now))
	odd := newDeal()
	must(t, odd.RequestCod(domain.Buyer, uuid.NewV7(), 10_500, recipient, domain.Listing{Price: 10_500, AllowOffers: true, Status: domain.ListingActive}, now))
}

// UC-DEAL-02 E6 · BR-DEAL-03.
func TestOfferRange(t *testing.T) {
	t.Parallel()
	at := func(price int64) domain.Listing {
		return domain.Listing{Price: price, AllowOffers: true, Status: domain.ListingActive}
	}
	cases := []struct {
		name    string
		l       domain.Listing
		offer   int64 // the buyer's open offer, 0 for none
		counter int64 // the seller's counter to it, 0 for none
		by      domain.Party
		want    domain.Range
		ok      bool
	}{
		{"buyer, listed price", at(1_500_000), 0, 0, domain.Buyer, domain.Range{Min: 750_000, Max: 1_499_000}, true},
		{"buyer, cheapest listing", at(10_000), 0, 0, domain.Buyer, domain.Range{Min: 5_000, Max: 9_000}, true},
		{"buyer, odd price", at(10_500), 0, 0, domain.Buyer, domain.Range{Min: 6_000, Max: 10_000}, true},
		{"buyer, under a counter", at(1_500_000), 1_000_000, 1_200_000, domain.Buyer, domain.Range{Min: 750_000, Max: 1_199_000}, true},
		{"seller, over an offer", at(1_500_000), 1_000_000, 0, domain.Seller, domain.Range{Min: 1_001_000, Max: 1_499_000}, true},
		{"seller, offer one step under", at(1_500_000), 1_499_000, 0, domain.Seller, domain.Range{}, false},
		{"buyer with an open offer", at(1_500_000), 1_000_000, 0, domain.Buyer, domain.Range{}, false},
		{"seller with nothing open", at(1_500_000), 0, 0, domain.Seller, domain.Range{}, false},
		{"buyer, no offers", domain.Listing{Price: 1_500_000, Status: domain.ListingActive}, 0, 0, domain.Buyer, domain.Range{}, false},
		{"buyer, paused listing", domain.Listing{Price: 1_500_000, AllowOffers: true, Status: domain.ListingPaused}, 0, 0, domain.Buyer, domain.Range{}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := newDeal()
			if c.offer != 0 {
				must(t, d.Offer(domain.Buyer, c.offer, recipient, at(c.l.Price), now))
			}
			if c.counter != 0 {
				must(t, d.Counter(domain.Seller, c.counter, at(c.l.Price), now))
			}
			got, ok := d.OfferRange(c.by, c.l)
			if got != c.want || ok != c.ok {
				t.Fatalf("got %+v %v", got, ok)
			}
		})
	}
}

// UC-DEAL-02 E6 · BR-DEAL-03.
func TestOfferAmounts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		by      domain.Party
		amount  int64
		problem string
	}{
		{"not a multiple of 1,000", domain.Buyer, 1_000_500, "step"},
		{"under half the price", domain.Buyer, 749_000, "out_of_range"},
		{"the listed price", domain.Buyer, 1_500_000, "out_of_range"},
		{"a counter at the offer", domain.Seller, 1_000_000, "out_of_range"},
		{"a counter at the listed price", domain.Seller, 1_500_000, "out_of_range"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := newDeal()
			if c.by == domain.Seller {
				must(t, d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now))
			}
			err := d.Offer(c.by, c.amount, recipient, onSale, now)
			if c.by == domain.Seller {
				err = d.Counter(c.by, c.amount, onSale, now)
			}
			if !errors.Is(err, domain.ErrInvalidAmount) || apperr.From(err).Fields["amount"] != c.problem {
				t.Fatalf("%v", err)
			}
		})
	}
}

func TestListingChanged(t *testing.T) {
	t.Parallel()
	offered := func(t *testing.T) domain.Deal {
		t.Helper()
		d := newDeal()
		must(t, d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now))
		d.Saved(uuid.NewV7())
		return d
	}
	cases := []struct {
		name string
		l    domain.Listing
		want domain.MoveKind // "" for no change
	}{
		{"same listing", onSale, ""},
		{"paused at the same price", domain.Listing{Price: 1_500_000, AllowOffers: true, Status: domain.ListingPaused}, ""},
		{"new price", domain.Listing{Price: 1_400_000, AllowOffers: true, Status: domain.ListingActive}, domain.MovePriceChanged},
		{"new price while paused", domain.Listing{Price: 1_400_000, AllowOffers: true, Status: domain.ListingPaused}, domain.MovePriceChanged},
		{"offers off", domain.Listing{Price: 1_500_000, Status: domain.ListingActive}, domain.MoveOffersClosed},
		{"hidden", domain.Listing{Price: 1_500_000, AllowOffers: true, Status: domain.ListingHidden}, domain.MoveListingClosed},
		{"gone", domain.Listing{Price: 1_500_000, AllowOffers: true, Status: domain.ListingGone}, domain.MoveListingClosed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := offered(t)
			changed := d.ListingChanged(c.l, now)
			if changed != (c.want != "") {
				t.Fatalf("changed %v", changed)
			}
			if !changed {
				if d.OpenPrice() == nil {
					t.Fatal("the open price went")
				}
				return
			}
			p := d.Pending()
			if d.OpenPrice() != nil || len(p) != 1 || p[0].Kind != c.want || p[0].By != domain.System {
				t.Fatalf("%+v %+v", d.State(), p)
			}
			if c.want == domain.MovePriceChanged && p[0].Amount != c.l.Price {
				t.Fatalf("amount %d", p[0].Amount)
			}
			d.Saved(uuid.NewV7())
			if d.ListingChanged(c.l, now) {
				t.Fatal("a second call changed the deal again")
			}
		})
	}
}

// An open price expires Waits.Offer after it was made; a timer for an
// older one leaves a newer one alone.
//
// UC-DEAL-02 A3.
func TestOfferExpired(t *testing.T) {
	t.Parallel()
	d := newDeal()
	must(t, d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now))
	must(t, d.Counter(domain.Seller, 1_300_000, onSale, later))
	if err := d.OfferExpired(now, later); !errors.Is(err, domain.ErrMoveNotAllowed) {
		t.Fatalf("the offer's timer expired the counter: %v", err)
	}
	if got := d.OpenPrice().ExpiresAt(domain.OrderWaits); !got.Equal(later.Add(72 * time.Hour)) {
		t.Fatalf("expires at %v", got)
	}
	must(t, d.OfferExpired(later, later.Add(72*time.Hour)))
	if d.OpenPrice() != nil {
		t.Fatalf("%+v", d.State())
	}
	if m := last(&d); m.Kind != domain.MoveOfferExpired || m.By != domain.System || m.Amount != 0 || m.OrderID != nil || m.InChat() {
		t.Fatalf("%+v", m)
	}
	if _, ok := d.OfferRange(domain.Buyer, onSale); !ok {
		t.Fatal("the buyer may not offer again")
	}
}

func TestPartyOf(t *testing.T) {
	t.Parallel()
	buyer, seller := uuid.NewV7(), uuid.NewV7()
	d := domain.Open(uuid.NewV7(), uuid.NewV7(), uuid.NewV7(), buyer, seller, now)
	if p, ok := d.PartyOf(buyer); p != domain.Buyer || !ok {
		t.Fatal("buyer")
	}
	if p, ok := d.PartyOf(seller); p != domain.Seller || !ok {
		t.Fatal("seller")
	}
	if _, ok := d.PartyOf(uuid.NewV7()); ok {
		t.Fatal("a stranger is a party")
	}
}

// A listing change voids the open price at once, before ListingChanged
// records it.
//
// UC-DEAL-02 E7.
func TestStaleOpenPrice(t *testing.T) {
	t.Parallel()
	t.Run("offers off", func(t *testing.T) {
		t.Parallel()
		d := newDeal()
		must(t, d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now))
		off := domain.Listing{Price: 1_500_000, Status: domain.ListingActive}
		if _, ok := d.OfferRange(domain.Seller, off); ok {
			t.Fatal("the seller may counter an offer the listing no longer takes")
		}
		if err := d.Counter(domain.Seller, 1_200_000, off, now); !errors.Is(err, domain.ErrMoveNotAllowed) {
			t.Fatalf("counter: %v", err)
		}
		if err := d.Accept(domain.Seller, uuid.NewV7(), 1_000_000, off, now); !errors.Is(err, domain.ErrPriceChanged) {
			t.Fatalf("seller accepts: %v", err)
		}
		if d.OpenFor(off) != nil {
			t.Fatal("the view shows a voided offer")
		}
		if err := d.Accept(domain.Buyer, uuid.NewV7(), 1_500_000, off, now); !errors.Is(err, domain.ErrMoveNotAllowed) {
			t.Fatalf("buyer accepts the listed price: %v", err)
		}
		must(t, d.RequestCod(domain.Buyer, uuid.NewV7(), 1_500_000, recipient, off, now))
	})
	t.Run("price drop", func(t *testing.T) {
		t.Parallel()
		d := newDeal()
		must(t, d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now))
		must(t, d.Counter(domain.Seller, 1_400_000, onSale, now))
		cheaper := domain.Listing{Price: 1_200_000, AllowOffers: true, Status: domain.ListingActive}
		if err := d.RequestCod(domain.Buyer, uuid.NewV7(), 1_400_000, recipient, cheaper, now); !errors.Is(err, domain.ErrPriceChanged) {
			t.Fatalf("order at the old counter: %v", err)
		}
		if r, ok := d.OfferRange(domain.Buyer, cheaper); !ok || r != (domain.Range{Min: 600_000, Max: 1_199_000}) {
			t.Fatalf("range %+v %v", r, ok)
		}
		must(t, d.Offer(domain.Buyer, 1_100_000, recipient, cheaper, now))
		if o := d.OpenFor(cheaper); o == nil || o.By != domain.Buyer || o.Amount != 1_100_000 {
			t.Fatalf("%+v", o)
		}
	})
}

// Every move a person makes and every order step goes to chat; a change of
// the listing does not.
func TestMoveInChat(t *testing.T) {
	t.Parallel()
	for kind, want := range map[domain.MoveKind]bool{
		domain.MoveOffer: true, domain.MoveCounter: true, domain.MoveAccept: true, domain.MoveDecline: true,
		domain.MoveWithdraw: true, domain.MoveCancel: true, domain.MoveCodRequested: true, domain.MoveShipped: true,
		domain.MoveShipmentUpdated: true, domain.MoveCompleted: true, domain.MoveFailed: true, domain.MoveOrderCancelled: true,
		domain.MovePriceChanged: false, domain.MoveOffersClosed: false, domain.MoveListingClosed: false, domain.MoveOfferExpired: false,
		"unknown": false,
	} {
		if got := (domain.Move{Kind: kind}).InChat(); got != want {
			t.Errorf("%s: %v", kind, got)
		}
	}
}

func TestListRoleParty(t *testing.T) {
	t.Parallel()
	for role, want := range map[domain.ListRole]domain.Party{domain.RoleBuying: domain.Buyer, domain.RoleSelling: domain.Seller} {
		if got := role.Party(); got != want {
			t.Errorf("%s: %s, want %s", role, got, want)
		}
	}
}
