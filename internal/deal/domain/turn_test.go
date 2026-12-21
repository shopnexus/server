package domain_test

import (
	"testing"
	"uuid"

	"github.com/shopnexus/server/internal/deal/domain"
)

func TestTurnOf(t *testing.T) {
	t.Parallel()
	cheaper := domain.Listing{Price: 1_200_000, AllowOffers: true, Status: domain.ListingActive}
	cases := []struct {
		name          string
		deal          func(*testing.T) domain.Deal
		listing       domain.Listing
		buyer, seller bool
		active        bool
	}{
		{"nothing open", func(*testing.T) domain.Deal { return newDeal() }, onSale, false, false, true},
		{"the buyer's offer", func(t *testing.T) domain.Deal {
			t.Helper()
			d := newDeal()
			must(t, d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now))
			return d
		}, onSale, false, true, true},
		{"the seller's counter", func(t *testing.T) domain.Deal {
			t.Helper()
			d := newDeal()
			must(t, d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now))
			must(t, d.Counter(domain.Seller, 1_300_000, onSale, now))
			return d
		}, onSale, true, false, true},
		{"an offer a new listed price voided", func(t *testing.T) domain.Deal {
			t.Helper()
			d := newDeal()
			must(t, d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now))
			return d
		}, cheaper, false, false, true},
		{"an accepted offer's pending order", agreed, onSale, false, true, true},
		{"a pending order", pending, onSale, false, true, true},
		{"a shipped order", shipped, reserved, false, false, true},
		{"a cancelled order", func(t *testing.T) domain.Deal {
			t.Helper()
			d := pending(t)
			must(t, d.CancelPendingOrder(domain.Buyer, d.Order().ID, now))
			return d
		}, onSale, false, false, true},
		{"an offer accepted again after a failed delivery", func(t *testing.T) domain.Deal {
			t.Helper()
			d := reported(t, domain.ShipmentFailed)
			must(t, d.Offer(domain.Buyer, 1_000_000, recipient, onSale, now))
			must(t, d.Accept(domain.Seller, uuid.NewV7(), 1_000_000, onSale, now))
			return d
		}, onSale, false, true, true},
		{"sold", func(t *testing.T) domain.Deal {
			t.Helper()
			d := shipped(t)
			must(t, d.ConfirmReceipt(domain.Buyer, d.Order().ID, now))
			return d
		}, gone, false, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := c.deal(t)
			if got := d.TurnOf(domain.Buyer, c.listing); got != c.buyer {
				t.Errorf("buyer's turn %v, want %v", got, c.buyer)
			}
			if got := d.TurnOf(domain.Seller, c.listing); got != c.seller {
				t.Errorf("seller's turn %v, want %v", got, c.seller)
			}
			if d.Active() != c.active {
				t.Errorf("active %v, want %v", d.Active(), c.active)
			}
		})
	}
}
